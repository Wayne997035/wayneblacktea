// Package mcp — tools_reconcile.go exposes the reconcile_merged_prs MCP tool.
// Closes the "PR merged but task still pending" gap (sprint
// feature/gtd-enforce-server-side GTD-fix 9/12).
//
// Same payload semantics as the HTTP /api/tasks/reconcile-merged-prs endpoint
// (handler/reconcile_handler.go). Kept structurally distinct so MCP and HTTP
// surfaces can evolve independently — duplication is intentional.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/completioncandidate"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/mergedprs"
	"github.com/Wayne997035/wayneblacktea/v2/internal/outcome"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v2/internal/sanitize"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/google/uuid"
	"github.com/mark3labs/mcp-go/mcp"
	mcpsrv "github.com/mark3labs/mcp-go/server"
)

// reconcileMCPMaxEntries mirrors the HTTP handler cap. Kept separate so we
// don't have to import the handler package (cycle risk).
const reconcileMCPMaxEntries = 200

// reconcileMCPMaxStringField mirrors the HTTP handler cap.
const reconcileMCPMaxStringField = 4 * 1024

// registerReconcileTools wires reconcile_merged_prs into the MCP server.
func (s *Server) registerReconcileTools(ms *mcpsrv.MCPServer) {
	ms.AddTool(mcp.NewTool(
		"reconcile_merged_prs",
		mcp.WithDescription(
			"Accepts a Claude-supplied list of recently-merged PRs and matches them "+
				"against pending/in_progress tasks by pr_url or branch_name. TWO-STEP: "+
				"the first call (confirm absent/false) only PREVIEWS matches — returns "+
				"{matches, ambiguous, no_match, reconcile_token, expires_at} — and does "+
				"NOT complete any tasks. The second call MUST include confirm=true and "+
				"the reconcile_token from the first call to actually apply the "+
				"completions computed during preview; on the second call any resent "+
				"payload is ignored entirely — only the exact match-set computed during "+
				"preview is applied. Tokens expire after 60s. Idempotent: a preview for "+
				"an already-applied batch shows those tasks in no_match. Ambiguous "+
				"branch_name matches (>1 task on same branch) auto-apply the "+
				"most-recent task; siblings are surfaced ONLY in this call's own "+
				"'ambiguous' response field for manual resolution — they are NOT "+
				"persisted as completion_candidates rows, so a client that needs to "+
				"act on them later must capture this response. "+
				"Payload: {\"merged_prs\":[{\"url\":\"...\",\"head_ref\":\"...\","+
				"\"merged_at\":\"RFC3339\",\"title\":\"...\",\"body\":\"...\","+
				"\"repo\":\"owner/repo\"}, ...]}",
		),
		mcp.WithString("payload",
			mcp.Description("JSON string of {\"merged_prs\":[...]}. Required on the "+
				"preview call (confirm absent/false); ignored entirely when confirm=true. "+
				"Same shape as POST /api/tasks/reconcile-merged-prs.")),
		mcp.WithBoolean("confirm",
			mcp.Description("Set true on the second call to apply the completions computed during preview")),
		mcp.WithString("reconcile_token",
			mcp.Description("Token returned by the preview call; required when confirm=true")),
	), s.handleReconcileMergedPRs)
}

// reconcileMCPPayload is the parsed payload string.
type reconcileMCPPayload struct {
	MergedPRs []reconcileMCPMergedPR `json:"merged_prs"`
}

// reconcileMCPMergedPR mirrors the HTTP handler shape — kept local so MCP can
// own its own validation messages.
type reconcileMCPMergedPR struct {
	URL      string `json:"url"`
	HeadRef  string `json:"head_ref"`
	MergedAt string `json:"merged_at"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	Repo     string `json:"repo"`
}

type reconcileMCPMatch struct {
	TaskID    string `json:"task_id"`
	Reason    string `json:"reason"`
	PRUrl     string `json:"pr_url"`
	PRHeadRef string `json:"pr_head_ref"`
	// Applied is parity with the HTTP twin's matchSummary.Applied
	// (internal/handler/reconcile_handler.go) — lets a caller distinguish
	// "matched and applied" from "matched but TOCTOU-skipped" per task,
	// instead of only seeing the aggregate "applied":N count. No omitempty,
	// matching the HTTP twin's plain-bool convention exactly.
	Applied bool `json:"applied"`
}

type reconcileMCPAmbiguous struct {
	TaskID    string `json:"task_id"`
	Reason    string `json:"reason"`
	PRUrl     string `json:"pr_url"`
	PRHeadRef string `json:"pr_head_ref"`
}

// reconcileMatchesOut converts gtd.Match values into the MCP-JSON shape.
// Shared by the preview response (matches computed just now) and the confirm
// response (matches echoed back from the stored reconcileConfirmation).
//
// [F160-01/02] PRUrl is regex-shape-constrained at input parsing
// (reconcileMCPValidate: validator.GitHubPRURLRe), which forecloses forged
// marker text on its own. PRHeadRef is only screened for control characters
// there (reconcileMCPHasControlChars) — no newlines, but the marker text
// itself is single-line, so a caller-supplied head_ref could still smuggle
// it verbatim. safetext.NeutralizeBoundaryMarkers here matches the same defence-in-
// depth judgement neutralizeSessionMetadataFields (tools_worksession.go)
// already applies to its own single-line-enforced fields.
//
// appliedIDs supplies the per-task Applied value; a nil map
// (the preview call site) makes every entry read Applied:false via Go's
// zero-value-on-nil-map-read semantics — accurate at preview time, since
// nothing has been applied yet, and needs no special-casing.
func reconcileMatchesOut(matches []gtd.Match, appliedIDs map[uuid.UUID]bool) []reconcileMCPMatch {
	out := make([]reconcileMCPMatch, 0, len(matches))
	for _, m := range matches {
		out = append(out, reconcileMCPMatch{
			TaskID: m.TaskID.String(), Reason: string(m.Reason),
			PRUrl: m.PRUrl, PRHeadRef: safetext.NeutralizeBoundaryMarkers(m.PRHeadRef),
			Applied: appliedIDs[m.TaskID], // [F0929-59]
		})
	}
	return out
}

// reconcileAmbiguousOut converts gtd.Ambiguous values into the MCP-JSON
// shape. See reconcileMatchesOut's doc comment for PRHeadRef's treatment.
func reconcileAmbiguousOut(ambig []gtd.Ambiguous) []reconcileMCPAmbiguous {
	out := make([]reconcileMCPAmbiguous, 0, len(ambig))
	for _, a := range ambig {
		out = append(out, reconcileMCPAmbiguous{
			TaskID: a.TaskID.String(), Reason: string(a.Reason),
			PRUrl: a.PRUrl, PRHeadRef: safetext.NeutralizeBoundaryMarkers(a.PRHeadRef),
		})
	}
	return out
}

// handleReconcileMergedPRs implements the reconcile_merged_prs 2-step confirm
// flow (mirrors handleDeleteTask, tools_gtd.go:1097-1181). confirm
// absent/false dispatches to the preview branch (read-only match computation,
// no completion); confirm=true dispatches to the confirm branch (applies the
// EXACT match-set computed during a prior preview call, identified by a
// server-issued reconcile_token — never a resent payload).
//
// This closes a Least-Agency gap: a prompt-injected/fabricated "PR merged"
// claim can no longer silently complete real tasks in a single tool call.
func (s *Server) handleReconcileMergedPRs(
	ctx context.Context,
	req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	if boolArg(args, "confirm") {
		return s.handleReconcileMergedPRsConfirm(ctx, args)
	}
	return s.handleReconcileMergedPRsPreview(ctx, args)
}

// handleReconcileMergedPRsPreview implements step 1: validate + persist
// observed PRs + compute matches/ambiguous/fuzzy-candidates, but NEVER call
// BatchCompleteTasksByPRMatch or WriteAutoApplied. Issues a one-time
// reconcile_token bound to the exact result computed here.
func (s *Server) handleReconcileMergedPRsPreview(
	ctx context.Context,
	args map[string]any,
) (*mcp.CallToolResult, error) {
	raw := stringArg(args, "payload")
	if raw == "" {
		return mcp.NewToolResultError("payload is required"), nil
	}

	var p reconcileMCPPayload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return inputErrorResult("invalid payload JSON", err), nil
	}
	// Short-circuit BEFORE the prune+cap+token-issuance block below. Without
	// this check, a completely empty merged_prs:[] payload still ran the full
	// preview flow and unconditionally issued a reconcile_token — an
	// attacker/prompt-injected agent could call this maxPendingReconciles
	// (256) times at zero real cost to fill s.reconcileTokens, causing every
	// legitimate preview call to fail with "too many pending reconciliations
	// in flight" (a rolling, near-zero-cost functional DoS). Rejecting empty
	// payloads here means they never consume token-cap budget.
	if len(p.MergedPRs) == 0 {
		return mcp.NewToolResultError("merged_prs must contain at least 1 entry"), nil
	}
	if len(p.MergedPRs) > reconcileMCPMaxEntries {
		return mcp.NewToolResultError(
			fmt.Sprintf("merged_prs exceeds %d entries per call", reconcileMCPMaxEntries),
		), nil
	}

	prs, msg := reconcileMCPValidate(p.MergedPRs)
	if msg != "" {
		return mcp.NewToolResultError(msg), nil
	}

	// Persist every observed PR into merged_prs_observed (Phase 2 audit
	// trail). Idempotent on the url UNIQUE INDEX. Persistence failure does
	// NOT fail the tool call — log + continue so the exact-match path still
	// runs end-to-end.
	reconcileMCPPersistObserved(ctx, s.mergedPRsStore, prs)

	resolve := s.reconcileRepoResolver(ctx)
	result, err := gtd.MatchMergedPRs(ctx, s.gtd, prs, resolve)
	if err != nil {
		return storeErrorResult("match", err), nil
	}

	// BatchCompleteTasksByPRMatch and WriteAutoApplied are deliberately NOT
	// called here — that is the entire point of the split. They only run in
	// handleReconcileMergedPRsConfirm, against the token-bound result stored
	// below.
	candidateWrites := 0
	if cs := s.reconcileCandidateStore(); cs != nil {
		// Clarification 3: exclude every task that was just exactly matched
		// (result.Matches) from fuzzy-candidate consideration for this call.
		// Under the old (single-call) flow, BatchCompleteTasksByPRMatch ran
		// BEFORE the fuzzy scan, so an exactly-matched task was already
		// completed (and had pr_url set) by the time isFuzzyEligible ran,
		// naturally excluding it. Under this split, the fuzzy write now runs
		// BEFORE completion (during preview), so without this explicit
		// exclusion an exactly-matched task that also happens to be
		// fuzzy-eligible would spuriously get a completion_candidates row it
		// never would have gotten before. This keeps the observable
		// fuzzy-candidate behavior for exactly-matched tasks identical to
		// today regardless of the new call ordering.
		excludeExactMatches := make(map[uuid.UUID]bool, len(result.Matches))
		for _, m := range result.Matches {
			excludeExactMatches[m.TaskID] = true
		}
		candidateWrites = reconcileMCPWriteFuzzyCandidates(ctx, s.gtd, cs, prs, excludeExactMatches, resolve)
	}
	// [F0925-31] Branch hits whose task repo is unknown are never confirmed
	// into completions; they are recorded as pending candidates now, the
	// same moment fuzzy candidates are.
	unverifiedWrites := reconcileMCPWriteUnverifiedCandidates(ctx, s.reconcileCandidateStore(), result.UnverifiedRepo)
	candidateWrites += unverifiedWrites

	// Round-3 Finding 1: gate token issuance on the MATCH RESULT, not merely
	// on payload non-emptiness. The len(p.MergedPRs)==0 short-circuit above
	// only rejects a trivially-empty payload; it does nothing against a
	// syntactically-valid, non-empty, but semantically-bogus payload (e.g. a
	// well-formed GitHub PR URL / branch name that matches ZERO real tasks).
	// Such a payload previously still fell through to the prune+cap+token
	// block below and unconditionally consumed one of the maxPendingReconciles
	// (256) cap slots — looping 257 such minimal-cost, zero-real-knowledge
	// payloads filled the entire cap and denied every legitimate caller.
	// Crafting a payload that instead produces a real Match or Ambiguous hit
	// requires knowing an actual branch name / PR URL already linked to a
	// real task in this workspace — a materially higher bar than the
	// zero-knowledge bypass this closes. "Nothing to confirm" calls are
	// answered directly here (no reconcile_token, no cap-slot consumption,
	// no error — this is a normal, successful outcome) instead of falling
	// through to token issuance.
	if len(result.Matches) == 0 && len(result.Ambiguous) == 0 {
		return jsonText(map[string]any{
			"status":                     "no_match",
			"matches":                    []reconcileMCPMatch{},
			"ambiguous":                  []reconcileMCPAmbiguous{},
			"applied":                    0,
			"no_match":                   result.NoMatch,
			"candidate_writes":           candidateWrites,
			"skipped_repo_mismatch":      result.SkippedRepoMismatch,
			"unverified_repo_candidates": unverifiedWrites,
			"message": "No merged_prs entry matched a pending/in_progress task; nothing to " +
				"confirm. No reconcile_token issued.",
		})
	}

	// Prune expired tokens and cap concurrent pending reconciliations (mirrors
	// tools_gtd.go:1128-1141's delete_task prune+cap logic). Reached only when
	// there is at least one Match or Ambiguous entry — see the gate above.
	var count int
	s.reconcileTokens.Range(func(k, v any) bool {
		rec, ok := v.(reconcileConfirmation)
		if !ok || s.now().After(rec.expiresAt) {
			s.reconcileTokens.Delete(k)
		} else {
			count++
		}
		return true
	})
	if count >= maxPendingReconciles {
		return mcp.NewToolResultError("too many pending reconciliations in flight; retry later"), nil
	}

	token := uuid.NewString()
	expires := s.now().Add(reconcileTokenTTL)
	// [F170-12] issuedBySession is captured from ctx ONLY — never from an
	// argument. A session id read out of the tool payload would let the
	// caller nominate whose token this is, which is the forgery this binding
	// exists to prevent (LLM tool input is adversarial; auditSessionID's doc
	// comment, tools_gtd.go, states the same rule for the audit path).
	s.reconcileTokens.Store(token, reconcileConfirmation{
		matches:         result.Matches,
		ambiguous:       result.Ambiguous,
		noMatch:         result.NoMatch,
		expiresAt:       expires,
		issuedBySession: currentSessionID(ctx),
	})

	return jsonText(map[string]any{
		"status":           "confirmation_required",
		"matches":          reconcileMatchesOut(result.Matches, nil), // preview: nothing applied yet
		"ambiguous":        reconcileAmbiguousOut(result.Ambiguous),
		"applied":          0,
		"no_match":         result.NoMatch,
		"candidate_writes": candidateWrites,
		"reconcile_token":  token,

		"skipped_repo_mismatch":      result.SkippedRepoMismatch,
		"unverified_repo_candidates": unverifiedWrites,
		"expires_at":                 expires.UTC().Format(time.RFC3339),
		"message": "Call reconcile_merged_prs again with confirm=true and reconcile_token " +
			"to apply these completions. Token expires in 60s.",
	})
}

// reconcileTokenMatchesSession reports whether rec (as stored by
// handleReconcileMergedPRsPreview) may be confirmed from ctx's current
// session.
//
// ⚠ [F170-20] WHAT THIS ACTUALLY PROVES — read this before building anything
// on top of it. issuedBySession is a CLIENT-SUPPLIED, UNAUTHENTICATED value.
// cmd/server/main.go constructs the streamable-HTTP transport with no session
// option, so mcp-go's default StatelessGeneratingSessionIdManager applies and
// its Validate checks the "mcp-session-" prefix and UUID format ONLY — it
// explicitly does not check existence, and handlePost takes the id straight
// from the request header for every non-initialize call. A caller can
// therefore put any well-formed id in the header and currentSessionID will
// return it.
//
// So this comparison is a proof of KNOWLEDGE of the victim's random session
// id, not a proof of identity. It is worth having: combined with the token it
// raises the attack precondition from "hold the token" to "hold the token AND
// know the victim's session id", and a full audit of every session-id writer
// (PR170 r1 security review, verified_clean) found no channel that discloses
// one. But what makes it safe today is that nothing happens to print the
// value — not any control. It is NOT an authentication boundary and MUST
// NEVER be the only thing guarding a side effect; a second server-issued
// secret (here: the token) has to be present too.
//
// Real per-actor identity would need server.WithSessionIdManager plus
// per-actor credentials. That was considered and deliberately declined —
// decision 6562eae6: single-tenant system, one user, so the benefit is
// ~zero against the cost of designing key issuance and rotation.
//
// [F170-12] (closes GTD [F160-11] "reconcile confirm token 無 session 綁定",
// PoC verified, OWASP LLM08) Deliberately identical in shape and in semantics to
// deletionTokenMatchesSession (tools_gtd.go) — same problem, so the same
// answer, rather than a second slightly-different rule to keep in sync.
// Comparison is plain equality against currentSessionID(ctx): the RAW value
// (possibly ""), NOT auditSessionID's process-level s.sessionID fallback. A
// token issued with no tracked session (rec.issuedBySession == "") can only
// match a confirming call that ALSO carries no tracked session, which is
// exactly "same untracked transport" (stdio, direct test calls) —
// currentSessionID never returns "" for a transport that has a real,
// mismatched session, so "" is not a wildcard. Using the s.sessionID fallback
// here instead would make every untracked-transport call match every OTHER
// untracked-transport call in the same process, which is the universal-key
// failure mode this function exists to avoid.
func reconcileTokenMatchesSession(ctx context.Context, rec reconcileConfirmation) bool {
	return currentSessionID(ctx) == rec.issuedBySession
}

// handleReconcileMergedPRsConfirm implements step 2: apply the EXACT
// match-set computed and stored during a prior preview call. Any payload
// argument resent alongside confirm=true is never parsed, validated, or read
// — this forecloses a bait-and-switch where a token obtained from a small
// legitimate preview is replayed against a confirm call carrying a
// different/larger fabricated payload.
func (s *Server) handleReconcileMergedPRsConfirm(
	ctx context.Context,
	args map[string]any,
) (*mcp.CallToolResult, error) {
	token := stringArg(args, "reconcile_token")
	if token == "" {
		return mcp.NewToolResultError("reconcile_token is required when confirm=true"), nil
	}
	// [F170-SEC-R3-03] Load, not LoadAndDelete: a REFUSAL must not spend the
	// token. This used to delete first and validate afterwards, so a confirm
	// carrying the right token from the wrong session destroyed the entry —
	// and the rightful caller's retry was then answered with "no pending
	// reconciliation", an explanation that had nothing to do with why it was
	// actually refused. The token is deleted below, once it is about to be
	// spent, plus on the two branches whose entry is unusable anyway.
	// tools_gtd.go's delete_task path is the same property and moves with it.
	stored, ok := s.reconcileTokens.Load(token)
	if !ok {
		return mcp.NewToolResultError(
			"no pending reconciliation for this reconcile_token; call without confirm first to obtain matches and a token",
		), nil
	}
	rec, ok := stored.(reconcileConfirmation)
	if !ok {
		// Unusable either way — drop it so a retry gets the plain "no pending
		// reconciliation" answer instead of this one until the TTL expires.
		s.reconcileTokens.Delete(token)
		return mcp.NewToolResultError("internal: reconcile token state corrupted"), nil
	}
	if s.now().After(rec.expiresAt) {
		s.reconcileTokens.Delete(token)
		return mcp.NewToolResultError("reconcile_token expired; call without confirm to obtain a new token"), nil
	}
	// [F170-12] The confirming call must present the same session id the
	// preview call carried. [F170-20]: that is a knowledge check, not an
	// identity check — see reconcileTokenMatchesSession's doc comment for
	// what it does and does not prove.
	//
	// A mismatch is an explicit tool ERROR, never a silent no-op and never a
	// silent success: a caller that is told "applied: 0" cannot tell "nothing
	// matched" from "you were refused", and the whole point of this branch is
	// that somebody tried to spend a token that was not theirs.
	//
	// [F170-SEC-R3-03] It is also not a silent INVALIDATION: the token stays
	// live for its remaining TTL so the session it was actually issued to can
	// still spend it. That is safe here for a specific reason — reaching this
	// branch already required presenting the token, so the refusal cannot
	// teach an attacker anything they did not already know. (The earlier
	// version of this comment justified the asymmetry as anti-brute-force;
	// that argument does not survive its own arithmetic — roughly 7,200
	// guesses fit in the 60s TTL, against a 122-bit UUID.)
	if !reconcileTokenMatchesSession(ctx, rec) {
		return mcp.NewToolResultError(
			"reconcile_token was issued to a different session; call reconcile_merged_prs without " +
				"confirm from that same session to obtain a new token",
		), nil
	}
	// [SEC171-02] Spend atomically. Load-then-Delete is check-then-act: two
	// concurrent confirms both passed validation before either deleted, and
	// both applied — measured at 6 of 40 iterations with 8 callers on a
	// barrier. server.go:227 documents this record as "consumed exactly once
	// by the confirm call", so the guarantee is stated; this is what enforces
	// it.
	//
	// LoadAndDelete rather than CompareAndDelete, and the reason is the KEY,
	// not the value: reconcileTokens is keyed by the token itself, so no other
	// caller's record can occupy this key and there is nothing to compare
	// against. (CompareAndDelete would also panic here — reconcileConfirmation
	// holds []gtd.Match and []gtd.Ambiguous, so it is uncomparable. Do not
	// "align" this with delete_task's CompareAndDelete if that ever changes;
	// they differ because their keys differ.)
	if _, ok := s.reconcileTokens.LoadAndDelete(token); !ok {
		return mcp.NewToolResultError(
			"no pending reconciliation for this reconcile_token; call without confirm first to obtain matches and a token",
		), nil
	}

	// appliedIDs is keyed by TaskID for exactly the matches whose guarded
	// UPDATE (status IN ('pending','in_progress') at apply time) actually
	// flipped a row this call — see gtd.StoreIface.BatchCompleteTasksByPRMatch
	// for the contract. A match whose task drifted away from
	// pending/in_progress in the preview->confirm window (e.g. cancelled) is
	// absent from this map even though it is still present in rec.matches.
	appliedIDs, err := s.gtd.BatchCompleteTasksByPRMatch(ctx, rec.matches)
	if err != nil {
		return storeErrorResult("batch complete", err), nil
	}

	// [F1224-145] [F1224-149] appliedIDs, not rec.matches: a task the guard
	// skipped was not closed by this call and gets no outcome. The ctx is
	// detached because the closing has already happened.
	outcomeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), outcome.MergedWriteTimeout)
	outcome.RecordMergedTasks(outcomeCtx, s.outcome, s.workspaceUUID(), appliedIDs)
	cancel()

	// Round-3 Finding 2: only write a completion_candidates 'auto_applied'
	// audit row for a match that appliedIDs confirms was GENUINELY applied
	// this call. Before this fix, the loop below ran unconditionally over
	// every rec.matches entry regardless of whether that task's guarded
	// UPDATE affected a row — so a task correctly protected by the TOCTOU
	// guard (e.g. cancelled between preview and confirm, tasks.status stays
	// 'cancelled') still got a persisted, FALSE completion_candidates row
	// claiming status='auto_applied'. That corrupts any dashboard/operator/
	// future-automation trusting completion_candidates as ground truth, and
	// the ON CONFLICT (task_id, reason) upsert would overwrite/close any
	// prior pending candidate state for that task. Filtering on appliedIDs
	// here closes that audit-trail integrity gap.
	candidateWrites := 0
	if cs := s.reconcileCandidateStore(); cs != nil {
		for _, m := range rec.matches {
			if !appliedIDs[m.TaskID] {
				continue
			}
			if werr := cs.WriteAutoApplied(ctx, m.TaskID,
				[]string{m.PRUrl}, m.PRUrl); werr != nil {
				// Same policy as the original single-call path — log via tool
				// error trail only on the final result; mid-loop failures are
				// surfaced via candidate_writes < applied so callers can
				// detect drift.
				continue
			}
			candidateWrites++
		}
	}

	return jsonText(map[string]any{
		"status":           "applied",
		"applied":          len(appliedIDs),
		"matches":          reconcileMatchesOut(rec.matches, appliedIDs),
		"ambiguous":        reconcileAmbiguousOut(rec.ambiguous),
		"no_match":         rec.noMatch,
		"candidate_writes": candidateWrites,
	})
}

// reconcileMCPValidate is the MCP twin of validateAndConvertMergedPRs in
// the HTTP handler. Kept separate so MCP error messages can evolve independently.
//
// Validation per entry — kept in sync with the HTTP handler:
//   - url MUST match GitHubPRURLRe
//   - head_ref MUST be non-empty AND not contain control characters
//   - repo MUST be non-empty AND match owner/repo slug pattern (slug flows
//     downstream into `gh -R <slug>` argv invocations)
//   - each string field MUST NOT exceed reconcileMCPMaxStringField runes
//   - merged_at MUST parse as RFC3339 when provided
func reconcileMCPValidate(in []reconcileMCPMergedPR) ([]gtd.MergedPR, string) {
	out := make([]gtd.MergedPR, 0, len(in))
	for i, e := range in {
		if e.URL == "" {
			return nil, fmt.Sprintf("merged_prs[%d].url is required", i)
		}
		if !validator.GitHubPRURLRe.MatchString(e.URL) {
			return nil, fmt.Sprintf("merged_prs[%d].url must be a valid GitHub PR URL", i)
		}
		if e.HeadRef == "" {
			return nil, fmt.Sprintf("merged_prs[%d].head_ref is required", i)
		}
		if reconcileMCPHasControlChars(e.HeadRef) {
			return nil, fmt.Sprintf("merged_prs[%d].head_ref must not contain control characters", i)
		}
		if e.Repo == "" {
			return nil, fmt.Sprintf("merged_prs[%d].repo is required", i)
		}
		if !validator.RepoSlugRe.MatchString(e.Repo) {
			return nil, fmt.Sprintf("merged_prs[%d].repo must match owner/repo slug pattern", i)
		}
		for _, p := range []struct{ name, val string }{
			{"url", e.URL},
			{"head_ref", e.HeadRef},
			{"title", e.Title},
			{"body", e.Body},
			{"repo", e.Repo},
		} {
			if len([]rune(p.val)) > reconcileMCPMaxStringField {
				return nil, fmt.Sprintf("merged_prs[%d].%s exceeds 4 KiB", i, p.name)
			}
		}

		var merged time.Time
		if mt := strings.TrimSpace(e.MergedAt); mt != "" {
			if t, perr := time.Parse(time.RFC3339Nano, mt); perr == nil {
				merged = t
			} else if t, perr2 := time.Parse(time.RFC3339, mt); perr2 == nil {
				merged = t
			} else {
				return nil, fmt.Sprintf("merged_prs[%d].merged_at must be RFC3339", i)
			}
		}

		out = append(out, gtd.MergedPR{
			URL:      strings.TrimSpace(e.URL),
			HeadRef:  e.HeadRef,
			MergedAt: merged,
			Title:    sanitize.Notes(e.Title),
			Body:     sanitize.Notes(e.Body),
			Repo:     sanitize.Notes(e.Repo),
		})
	}
	return out, ""
}

func reconcileMCPHasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7F {
			return true
		}
	}
	return false
}

// reconcileRepoResolver builds the task → github_slug resolver for one
// reconcile call ([F0925-31]). Any load failure degrades to "every repo
// unknown", which only turns auto-closes into candidates.
func (s *Server) reconcileRepoResolver(ctx context.Context) gtd.RepoResolver {
	if s.reconcileResolverOverride != nil {
		return s.reconcileResolverOverride
	}
	unknown := func(db.Task) (string, bool) { return "", false }
	if s.workspace == nil || s.gtd == nil {
		return unknown
	}
	projects, err := s.gtd.ProjectsFiltered(ctx, "all")
	if err != nil {
		slog.Warn("reconcile_mcp: loading projects for repo resolver failed", "err", err)
		return unknown
	}
	repos, err := s.workspace.ActiveRepos(ctx)
	if err != nil {
		slog.Warn("reconcile_mcp: loading repos for repo resolver failed", "err", err)
		return unknown
	}
	return gtd.NewRepoResolver(projects, repos)
}

// reconcileMCPWriteUnverifiedCandidates records branch hits whose task repo
// is unknown as pending candidates ([F0925-31]). Returns rows written.
func reconcileMCPWriteUnverifiedCandidates(ctx context.Context, store completioncandidate.Store, hits []gtd.Ambiguous) int {
	if store == nil {
		return 0
	}
	wrote := 0
	for _, a := range hits {
		if _, err := store.UpsertCandidate(ctx, completioncandidate.UpsertParams{
			TaskID:            a.TaskID,
			Reason:            completioncandidate.ReasonPRMergedRepoUnverified,
			Confidence:        completioncandidate.ConfidenceMedium,
			EvidenceRefs:      []string{"branch_name_exact:repo_unverified", a.PRUrl},
			SuggestedArtifact: a.PRUrl,
		}); err != nil {
			slog.Warn("reconcile_mcp: unverified-repo candidate upsert failed", "err", err, "task_id", a.TaskID)
			continue
		}
		wrote++
	}
	return wrote
}

// reconcileCandidateStore returns the server's completion candidate store
// when the live store actually implements the full completioncandidate.Store
// interface (PG or SQLite). Returns nil when the feature is disabled or when
// the wired store is a narrowed fake (e.g. dashboard test stub) that doesn't
// expose WriteAutoApplied.
func (s *Server) reconcileCandidateStore() completioncandidate.Store {
	if s.completionCandidates == nil {
		return nil
	}
	if cs, ok := s.completionCandidates.(completioncandidate.Store); ok {
		return cs
	}
	return nil
}

// reconcileMCPCapBodyExcerpt truncates s at mergedprs.AuditBodyExcerptMaxLen
// runes (UTF-8 safe). Both HTTP and MCP surfaces share the same cap so the
// dashboard sees a consistent length budget; see internal/mergedprs/store.go
// for the canonical definition.
func reconcileMCPCapBodyExcerpt(s string) string {
	if s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= mergedprs.AuditBodyExcerptMaxLen {
		return s
	}
	return string(runes[:mergedprs.AuditBodyExcerptMaxLen])
}

// reconcileMCPPersistObserved upserts every PR into the merged_prs_observed
// table. nil store → no-op. Mirrors the HTTP handler's persistObservedPRs.
func reconcileMCPPersistObserved(
	ctx context.Context,
	store mergedprs.Store,
	prs []gtd.MergedPR,
) {
	if store == nil || len(prs) == 0 {
		return
	}
	for _, pr := range prs {
		err := store.Upsert(ctx, mergedprs.UpsertParams{
			Repo:        pr.Repo,
			URL:         pr.URL,
			HeadRef:     pr.HeadRef,
			Title:       pr.Title,
			BodyExcerpt: reconcileMCPCapBodyExcerpt(pr.Body),
			MergedAt:    pr.MergedAt,
		})
		if err != nil {
			slog.Warn("reconcile_mcp persistObservedPRs",
				"err", err, "url", pr.URL, "repo", pr.Repo)
		}
	}
}

// reconcileMCPWriteFuzzyCandidates runs the Phase 2 fuzzy matcher and writes
// each hit as a 'medium'-confidence completion_candidate (reason=
// pr_merged_fuzzy). Returns the number of candidates persisted. Mirrors the
// HTTP handler's writeFuzzyCandidates.
//
// excludeTaskIDs (Clarification 3, see call site in
// handleReconcileMergedPRsPreview) is the set of task IDs that were just
// exactly matched by gtd.MatchMergedPRs in this same call — any fuzzy hit for
// one of these tasks is skipped. isFuzzyEligible already excludes tasks with
// branch_name or pr_url set (which is how an exact match occurs in the first
// place), so this exclusion is normally redundant with that filter; it is
// kept as an explicit belt-and-braces guard so the observable fuzzy-candidate
// behavior for exactly-matched tasks stays identical to today regardless of
// future isFuzzyEligible changes or new exact-match mechanisms.
func reconcileMCPWriteFuzzyCandidates(
	ctx context.Context,
	gtdStore gtd.StoreIface,
	candStore completioncandidate.Store,
	prs []gtd.MergedPR,
	excludeTaskIDs map[uuid.UUID]bool,
	resolve gtd.RepoResolver,
) int {
	if candStore == nil || len(prs) == 0 {
		return 0
	}
	tasks, err := gtdStore.Tasks(ctx, nil)
	if err != nil {
		slog.Warn("reconcile_mcp writeFuzzyCandidates: load tasks failed", "err", err)
		return 0
	}
	matches := gtd.MatchPendingTasksFuzzy(prs, tasks, resolve)
	if len(matches) == 0 {
		return 0
	}
	wrote := 0
	for _, m := range matches {
		if excludeTaskIDs[m.TaskID] {
			continue
		}
		slog.Info(
			"reconcile_mcp fuzzy match",
			"task_id", m.TaskID,
			"pr_url", m.PRURL,
			"score", m.Score,
			"reason", m.Reason,
		)
		_, upErr := candStore.UpsertCandidate(ctx, completioncandidate.UpsertParams{
			TaskID:            m.TaskID,
			Reason:            completioncandidate.ReasonPRMerged,
			Confidence:        completioncandidate.ConfidenceMedium,
			EvidenceRefs:      []string{m.Reason, m.PRURL},
			SuggestedArtifact: m.PRURL,
		})
		if upErr != nil {
			slog.Warn("reconcile_mcp writeFuzzyCandidates: upsert failed",
				"err", upErr, "task_id", m.TaskID, "pr_url", m.PRURL)
			continue
		}
		wrote++
	}
	return wrote
}
