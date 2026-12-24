package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/arch"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

const (
	maxSlugLen    = arch.SlugMaxLen
	maxSummaryLen = 8000
	maxFileMapRaw = 128 * 1024 // 128 KB

	// maxLastCommitSHAWriteBytes bounds last_commit_sha at write time
	// (validateLastCommitSHA's `len(*sha) >` check, which counts BYTES —
	// Go's len() on a string is always byte length).
	//
	// Value comes from PRODUCTION data, not from the shape of a single git
	// SHA. As of 2026-08-15 (PR #157 round 5, M-R9, security-engineer) the
	// `coverones` row's last_commit_sha stores a 14-repo `name:sha` map —
	// "multi-repo gateway:8a5ad46 user:5a501da kyc:c1b624a ... dev-stack:
	// 8e2c092" — 252 bytes, a multi-repo workspace convention, not a single
	// `git rev-parse HEAD` output. Measured with:
	//
	//   PGSSLROOTCERT=... psql "$DATABASE_URL" -At -c \
	//     "SELECT max(length(last_commit_sha)) FROM project_arch;"
	//
	// 512 gives that row ~2x headroom to grow without hitting another
	// cliff, while staying ~350x below the 180 KB unbounded case m-R7
	// closed (TestWrapUntrustedArchSnapshot_CJKWorstCaseByteBound).
	//
	// The previous value (128) was derived from the FIELD NAME, not from a
	// measurement ("a real SHA is 40 hex chars; git describe rarely exceeds
	// 50") — that reasoning never looked at what was actually stored, so it
	// missed the coverones row entirely: every upsert to it was hard-
	// rejected (never fixed by retrying — the value never got smaller) and
	// every read of it silently dropped 7 of the 15 stored `name:sha`
	// entries. If this bound needs to move again, measure production
	// first — do not re-derive it from the field name.
	//
	// m-R11 (GTD 25537a73, decision 0d1a41fc) is now fixed: last_commit_sha
	// is no longer patch semantics at the store layer (internal/arch/store.go,
	// internal/storage/sqlite/arch.go) — every upsert_project_arch call
	// unconditionally overwrites it, so a planted payload no longer
	// persists indefinitely; the next routine (mandatory) upsert clears it.
	// Raising this cap still raises the byte budget available to whatever
	// value IS written on any single call, independent of that fix.
	maxLastCommitSHAWriteBytes = 512

	// maxLastCommitSHAReadRunes bounds last_commit_sha at read time
	// (wrapUntrustedArchSnapshot's clipSafe call, which counts RUNES —
	// clipRunes/truncateRunes both range over `[]rune(s)`, not bytes).
	//
	// This is a SEPARATE constant from maxLastCommitSHAWriteBytes on
	// purpose and must not be merged back into one shared value (m-R10, R4
	// security review): before this split, a single `maxLastCommitSHALen`
	// was used at both call sites with a doc comment claiming a "byte cap
	// ... used at BOTH" — false for the read side, whose actual worst case
	// is up to 4x the documented byte count for astral (4-byte) runes (128
	// runes measured at 515 bytes worst case pre-fix, R4 security review
	// m-R10 / 5.5). Naming the unit in each constant is what makes that
	// class of error impossible to reintroduce silently — a reviewer
	// grepping for `maxLastCommitSHAReadRunes` in a byte-counting context
	// (or vice versa) has a mismatched name to flag, not just a mismatched
	// comment to miss.
	//
	// Set to the SAME numeric value as the write cap (512), not derived
	// independently, so that any value which cleared the write-time byte
	// check also clears the read-time rune check unclipped: byte count is
	// always >= rune count for UTF-8, so a string that fit in 512 bytes has
	// at most 512 runes, and 512 runes is therefore never a tighter bound
	// than the write cap already was. This is what keeps legitimate values
	// byte-for-byte on the way out — see
	// TestWrapUntrustedArchSnapshot_LegitSHAAndSlugByteForByte and
	// TestHandleUpsertProjectArch_ProductionCoveronesShapeRoundTrips.
	//
	// Worst-case OUTPUT size in bytes is therefore up to 512*4=2048 bytes
	// (all-astral-rune content on a pre-existing/legacy row that bypassed
	// the write gate entirely, before it existed) — still ~88x below the
	// 180 KB unbounded case m-R7 closed, so this does not reopen m-R7.
	maxLastCommitSHAReadRunes = 512
)

// [F1208-75] upsert_project_arch's tool-level description is capped at 260 B
// (TestUpsertProjectArchDescription_Shrunk); the trigger sentence moved to
// mcpInstructions ([F1208-74]).
func (s *Server) registerArchTools(ms *server.MCPServer) {
	ms.AddTool(mcp.NewTool(
		"upsert_project_arch",
		mcp.WithDescription(
			"Store or refresh a project's architecture snapshot. slug = repo name; "+
				"file_map = JSON object of path -> purpose. summary and file_map: omit to keep, "+
				"pass to replace. last_commit_sha REPLACES, even when omitted.",
		),
		mcp.WithString("slug", mcp.Description("Repository/project identifier (unique key)"), mcp.Required()),
		// [F0930-23] summary/file_map/last_commit_sha descriptions trimmed:
		// the omit/clear/replace semantics restated here were already stated
		// in the tool-level description above — freed budget for F0930-22's
		// 4 core-write-tool prefix notes without raising
		// coreToolSerializedMaxBytes.
		mcp.WithString("summary", mcp.Description(
			`Human-readable architecture description. Omit to leave untouched; `+
				`pass "" to clear, or any other string to replace it. `+
				// [F1210-04]
				`NEVER pass a summary_truncated one.`,
		)),
		mcp.WithString("file_map", mcp.Description(
			`JSON object mapping file path to purpose. Omit to leave untouched; `+
				`pass "" or "{}" to clear (both mean empty map), or a JSON object to replace it.`,
		)),
		mcp.WithString("last_commit_sha", mcp.Description(
			`Current git HEAD SHA (run git rev-parse HEAD). Omitting this field always `+
				`REPLACES the stored value with "" — it is never left untouched. This `+
				`server does not track drift itself — compare the returned `+
				`last_commit_sha against git rev-parse HEAD yourself when a refresh is due.`,
		)),
	), s.handleUpsertProjectArch)

	ms.AddTool(mcp.NewTool(
		"get_project_arch",
		mcp.WithDescription(
			"Retrieve the stored architecture snapshot for a project. This server "+
				"does not track drift itself — compare the returned last_commit_sha "+
				"with `git rev-parse HEAD` yourself to see whether a refresh is due. "+
				"Returns an error when no snapshot has been stored yet. "+
				// [F1210-04]
				"summary is clipped to 1200 runes (summary_truncated=true); include_full_summary=true "+
				"returns all. NEVER upsert_project_arch a truncated summary.",
		),
		mcp.WithString("slug", mcp.Description("Repository/project identifier"), mcp.Required()),
		mcp.WithBoolean("include_full_summary", mcp.Description(
			"Return the full summary (default: clipped).",
		)),
		mcp.WithBoolean("include_file_map", mcp.Description(
			"Include the file_map in the response (default false). file_map is the largest "+
				"field in this tool's response; call with include_file_map=true only when you "+
				"need the path→purpose index.",
		)),
	), s.handleGetProjectArch)
}

// validateArchSlug applies upsert_project_arch's slug gate: required,
// character-allow-listed, length-bounded. Split out of
// handleUpsertProjectArch to keep that function's cyclomatic complexity
// under the gocyclo threshold (build/.golangci.yml).
//
// slug is a free-text field with no enumeration surface (arch.StoreIface has
// no listing path — GetSnapshot requires an exact-match key), but it
// round-trips unmodified into the not-found error message (see
// handleGetProjectArch below) and, once stored, into every
// wrapUntrustedArchSnapshot response.
//
// The character gate is the workspace repo name rule ([F0925-29],
// validator.ValidRepoPathMax), shared with generate_project_status's slug and
// every repo_name column, so a repo's path-shaped name ("Flare-Go/auth") is a
// valid slug. It still satisfies security audit C-2: every boundary marker
// in internal/safetext/boundary_markers.go needs '=', '[' or whitespace, and
// the rule admits only [A-Za-z0-9._/-], so a marker like
// "=== END PROJECT ARCH ===" cannot be written into a NEW slug at all.
// Control characters, quotes and backticks stay excluded as well.
// maxSlugLen stays 128 here (NOT statusSlugMaxLen=64 — that cap is specific
// to generate_project_status's Haiku prompt budget, unrelated to this field).
func validateArchSlug(slug string) *mcp.CallToolResult {
	if slug == "" {
		return mcp.NewToolResultError("slug is required")
	}
	if len(slug) > maxSlugLen {
		return mcp.NewToolResultError(fmt.Sprintf("slug too long (max %d chars)", maxSlugLen))
	}
	if !validator.ValidRepoPathMax(slug, maxSlugLen) {
		return mcp.NewToolResultError("slug must be " + validator.RepoPathSegmentRule)
	}
	return nil
}

// validateLastCommitSHA applies upsert_project_arch's last_commit_sha gate:
// nil (field omitted) is always valid — there is nothing to validate,
// since the store now overwrites the column to "" in that case rather than
// preserving whatever was there (m-R11, unconditional overwrite; see
// arch.UpsertParams.LastCommitSHA's doc comment). A present value must be
// control-char-free and length-bounded. Split out of handleUpsertProjectArch
// for the same gocyclo reason as validateArchSlug above.
//
// last_commit_sha had NO control-char or length check before this (M-R6 /
// m-R7, R4 dispatch): it feeds a byte-for-byte equality comparison against
// `git rev-parse HEAD` for staleness and round-trips into every
// wrapUntrustedArchSnapshot response — so an unvalidated value planted here
// was a standing injection vector. m-R11 closed the "no self-healing write
// path" half of that (mcpInstructions' forced patch-back list, server.go,
// still never mentions this field by name, but the store no longer needs it
// to — every upsert clears/replaces the column regardless).
func validateLastCommitSHA(sha *string) *mcp.CallToolResult {
	if sha == nil {
		return nil
	}
	if reason := checkCommandField("last_commit_sha", *sha); reason != "" {
		return mcp.NewToolResultError("invalid params: " + reason)
	}
	if len(*sha) > maxLastCommitSHAWriteBytes {
		return mcp.NewToolResultError(fmt.Sprintf("last_commit_sha too long (max %d bytes)", maxLastCommitSHAWriteBytes))
	}
	return nil
}

func (s *Server) handleUpsertProjectArch(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()

	slug := stringArg(args, "slug")
	if errResult := validateArchSlug(slug); errResult != nil {
		return errResult, nil
	}

	// summary and file_map share one patch-semantics contract (security
	// review PR #157 round 3, unifying what M-3 originally fixed for
	// file_map alone): the key must be entirely ABSENT from args to mean
	// "leave the stored value untouched". optionalStringArg (and the
	// equivalent inline check below for file_map, which additionally
	// accepts and JSON-decodes its string) do NOT use stringArg, because
	// stringArg collapses "missing" and "present but not a string" into
	// the same "" — indistinguishable from "present with an explicit empty
	// value". A present key, even "", is an explicit instruction and
	// REPLACES the stored value, including clearing it. This matters
	// because the core protocol is read-then-write (get_project_arch ->
	// read changed files -> upsert_project_arch) and get_project_arch
	// defaults to omitting file_map (W2); an agent that follows the
	// protocol literally and never saw an existing value must not be able
	// to wipe it just by not mentioning it.
	//
	// last_commit_sha is parsed through the SAME optionalStringArg call
	// below — nil vs "present, even empty" is still a meaningful
	// distinction for TYPE validation (a JSON null or non-string value must
	// still be rejected, see TestHandleUpsertProjectArch_LastCommitSHA_
	// JSONNullRejected) — but it does NOT get the "absent preserves"
	// contract described above. m-R11 (decision 0d1a41fc) made this field
	// unconditionally overwritten at the store layer: omitting it clears it
	// to "" exactly like passing "" would. See
	// arch.UpsertParams.LastCommitSHA's doc comment for why (the mandatory
	// write-back list in mcpInstructions never includes this field, so
	// "absent preserves" meant an injected value here had no self-healing
	// path).
	summary, errResult := optionalStringArg(args, "summary")
	if errResult != nil {
		return errResult, nil
	}
	if summary != nil && len(*summary) > maxSummaryLen {
		return mcp.NewToolResultError(fmt.Sprintf("summary too long (max %d chars)", maxSummaryLen)), nil
	}

	lastCommitSHA, errResult := optionalStringArg(args, "last_commit_sha")
	if errResult != nil {
		return errResult, nil
	}
	if errResult := validateLastCommitSHA(lastCommitSHA); errResult != nil {
		return errResult, nil
	}

	var fileMap *map[string]string
	if rawVal, present := args["file_map"]; present {
		rawFileMap, ok := rawVal.(string)
		if !ok {
			return mcp.NewToolResultError("file_map must be a JSON string"), nil
		}
		if len(rawFileMap) > maxFileMapRaw {
			return mcp.NewToolResultError(fmt.Sprintf("file_map too large (max %d bytes)", maxFileMapRaw)), nil
		}
		m := map[string]string{}
		if rawFileMap != "" {
			if err := json.Unmarshal([]byte(rawFileMap), &m); err != nil {
				return inputErrorResult("file_map must be a valid JSON object", err), nil
			}
		}
		fileMap = &m
	}

	snap, err := s.arch.UpsertSnapshot(ctx, arch.UpsertParams{
		Slug:          slug,
		Summary:       summary,
		FileMap:       fileMap,
		LastCommitSHA: lastCommitSHA,
	})
	if err != nil {
		slog.Error("upsert_project_arch: store error", "err", err)
		return mcp.NewToolResultError("failed to store architecture snapshot"), nil
	}

	// This response goes through wrapUntrustedArchSnapshot too (R4 dispatch
	// round 1 finding, Lead self-review): before this, ONLY get_project_arch
	// was fenced/neutralised. An attacker who could reach upsert_project_arch
	// (e.g. a prompt-injected agent following the write-then-echo pattern
	// every MCP tool call implies) got their forged boundary marker reflected
	// straight back in THIS call's own response — no need to wait for a
	// subsequent get_project_arch. This applied to Summary too, which had
	// never been fenced on the upsert path even though it always was on the
	// get path.
	//
	// includeFileMap=true (not the get_project_arch default of false):
	// jsonText(snap) previously always echoed back whatever FileMap the store
	// returned, with no gating. Passing false here would silently drop
	// file_map from the upsert response — a real behaviour change with
	// unknown blast radius on any caller relying on it — so this preserves
	// that existing behaviour exactly (content neutralised, nothing hidden).
	// Flagged to Lead per dispatch round 1: this is the specific choice that
	// needed sign-off rather than being decided unilaterally.
	return jsonText(wrapUntrustedArchSnapshot(snap, true))
}

// optionalStringArg extracts args[key] using presence semantics: a nil
// *string return means key is entirely absent from args; a non-nil pointer
// — even to "" — means the key was present. The second return value is a
// ready-to-send MCP error result when the key is present but not a JSON
// string (e.g. a JSON null, a number, an array); nil otherwise.
//
// Callers decide what "absent" MEANS for their own field: for summary it is
// "caller wants the existing stored value preserved on upsert" (patch
// semantics). last_commit_sha uses this same function purely for the
// presence/type check — the STORE does not honor "absent preserves" for
// that field (m-R11, unconditional overwrite; see
// arch.UpsertParams.LastCommitSHA's doc comment) — nil still round-trips
// through to a nil UpsertParams.LastCommitSHA, it just no longer means
// "preserve" once it gets there. file_map has extra JSON-parsing validation
// on top of this same presence check and is handled inline above.
func optionalStringArg(args map[string]any, key string) (*string, *mcp.CallToolResult) {
	rawVal, present := args[key]
	if !present {
		return nil, nil
	}
	strVal, ok := rawVal.(string)
	if !ok {
		return nil, mcp.NewToolResultError(fmt.Sprintf("%s must be a string", key))
	}
	return &strVal, nil
}

func (s *Server) handleGetProjectArch(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()

	slug := stringArg(args, "slug")
	if slug == "" {
		return mcp.NewToolResultError("slug is required"), nil
	}

	snap, err := s.arch.GetSnapshot(ctx, slug)
	if err != nil {
		if errors.Is(err, arch.ErrNotFound) {
			// slug here is the caller's raw argument, not a stored value —
			// upsert_project_arch's validateArchSlug gate never runs on this
			// path, so an attacker can hand get_project_arch an arbitrarily
			// long, marker-laden slug and have it reflected back verbatim by
			// %q even though no row was ever written (R4 dispatch, ":181"
			// finding). clipSafe both neutralises any forged boundary marker
			// and bounds the length before it is quoted.
			safeSlug := clipSafe(slug, maxSlugLen)
			return mcp.NewToolResultError(fmt.Sprintf("no architecture snapshot found for %q — call upsert_project_arch first", safeSlug)), nil
		}
		slog.Error("get_project_arch: store error", "err", err)
		return mcp.NewToolResultError("failed to retrieve architecture snapshot"), nil
	}

	includeFileMap := boolArg(args, "include_file_map")
	return jsonText(buildArchResponse(snap, includeFileMap, boolArg(args, "include_full_summary")))
}

// archSummaryDefaultMaxRunes caps the summary get_project_arch returns by
// default. [F1210-04] The stored summary can reach maxSummaryLen (8,000) and
// this tool runs at every session start; callers that need the whole text
// pass include_full_summary=true.
const archSummaryDefaultMaxRunes = 1200

// archResponse is get_project_arch's wire type: the (already wrapped)
// snapshot plus a flag that makes a clipped summary visible. omitempty keeps
// the key absent when nothing was cut, same convention as description_truncated.
type archResponse struct {
	*arch.Snapshot
	SummaryTruncated bool `json:"summary_truncated,omitempty"`
}

// buildArchResponse clips the stored summary (unless includeFullSummary)
// BEFORE wrapUntrustedArchSnapshot fences it, so the closing fence marker
// always survives the clip. [F1210-04] The truncation test is on the stored
// summary's rune count, not on string inequality: neutralisation can change
// length.
func buildArchResponse(snap *arch.Snapshot, includeFileMap, includeFullSummary bool) archResponse {
	truncated := false
	src := snap
	if !includeFullSummary && utf8.RuneCountInString(snap.Summary) > archSummaryDefaultMaxRunes {
		cp := *snap
		cp.Summary = clipSafe(snap.Summary, archSummaryDefaultMaxRunes)
		src = &cp
		truncated = true
	}
	return archResponse{Snapshot: wrapUntrustedArchSnapshot(src, includeFileMap), SummaryTruncated: truncated}
}

// wrapUntrustedArchSnapshot returns a copy of snap with its untrusted free
// text made safe to read back into an LLM context:
//
//   - Summary is neutralised against forged boundary markers AND fenced. It is
//     an assistant's prose description of a repository, so a payload planted
//     in any file that assistant read (a README, a vendored dependency, an
//     outside contributor's PR) can reach it through upsert_project_arch,
//     which stores the text with no injection filtering.
//
//   - FileMap keys and values are neutralised but NOT fenced: they are short
//     path -> purpose pairs, and fencing each of up to 128 KB worth of entries
//     would bury the map in markers. Stripping the marker text is what stops
//     one of them faking a boundary for the fenced Summary above.
//
//   - Slug and LastCommitSHA are clipSafe'd (clip to maxSlugLen /
//     maxLastCommitSHAReadRunes respectively — the latter a RUNE cap, not
//     the write side's maxLastCommitSHAWriteBytes BYTE cap; see
//     maxLastCommitSHAReadRunes' own doc comment for why those are two
//     separate constants, neutralise, clip again) but NOT fenced — same
//     unfenced-but-neutralised treatment as FileMap, justified
//     the same way: they are short values (a repo identifier, a git SHA),
//     not prose. The clip step matters even though both fields also have a
//     write-time length cap (validateArchSlug / validateLastCommitSHA in
//     handleUpsertProjectArch): that cap only binds rows written AFTER it
//     shipped, so a row written before it — including one already poisoned
//     through the same gap this closes (R4 dispatch, M-R6/m-R7) — is not
//     retroactively cleaned and must still be bounded on the way out. This
//     matters for Slug too even though maxSlugLen predates this PR: the
//     LENGTH bound always applied, but no CHARACTER allow-list did, so a
//     pre-existing row can still carry a forged boundary marker (spaces,
//     `=`, parens are all outside the new `^[a-zA-Z0-9_\-]+$` allow-list but
//     were accepted by the old length-only check) — clipSafe's neutralise
//     step is what actually protects those legacy rows, the clip step is a
//     no-op for Slug in practice.
//
//     For any legitimate value (well under either cap), the clip step never
//     triggers and the byte-for-byte content survives untouched — see
//     TestWrapUntrustedArchSnapshot_LegitSHAAndSlugByteForByte, which pins
//     that a real SHA is not silently altered before it reaches the caller,
//     who is the one actually comparing it against `git rev-parse HEAD`
//     (this server does not compute staleness itself — see get_project_arch
//     and last_commit_sha's tool descriptions above).
//
// includeFileMap gates FileMap entirely: when false (the get_project_arch
// default), the neutralisation loop is skipped and out.FileMap is left nil —
// file_map is the largest field in this response, and the caller did not ask
// for it (W2, token-diet). When true, the field is populated exactly as
// before this option existed.
//
// The core protocol asks for get_project_arch at session start, so this is on
// the automatic path — the same reason the identically-worded fence existed
// while the snapshot was embedded in get_today_context (PR #156 reviewer M1 /
// security review M-3). A nil snapshot is returned unchanged.
func wrapUntrustedArchSnapshot(snap *arch.Snapshot, includeFileMap bool) *arch.Snapshot {
	if snap == nil {
		return nil
	}
	out := *snap
	out.Slug = clipSafe(snap.Slug, maxSlugLen)
	out.Summary = fenceArchSummary(snap.Summary)
	out.LastCommitSHA = clipSafe(snap.LastCommitSHA, maxLastCommitSHAReadRunes)
	out.FileMap = nil
	if includeFileMap && len(snap.FileMap) > 0 {
		fileMap := make(map[string]string, len(snap.FileMap))
		for path, purpose := range snap.FileMap {
			fileMap[safetext.NeutralizeBoundaryMarkers(path)] = safetext.NeutralizeBoundaryMarkers(purpose)
		}
		out.FileMap = fileMap
	}
	return &out
}
