package contextpack

import (
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
)

// ModelFieldMaxRunes is the per-field rune cap NeutralizeForModel applies to
// the free-text fields it clips. internal/mcp's gtdBodyMaxRunes is defined as
// this constant, so MCP responses and the runtime loop share this one limit.
const ModelFieldMaxRunes = 20000

// clipMarker is the single-rune (U+2026) marker appended to clipped text. One
// rune, so a clipped field costs cap+1 runes and the marker can never be split
// across a truncation boundary.
const clipMarker = "…"

// NeutralizeForModel returns a copy of pack with every free-text field that
// can carry stored text clipped (bounded + boundary-marker-neutralised) or
// neutralised, so the pack is safe to hand to a model. Both consumers share
// it: MCP (start_work, assemble_context) and the runtime loop's
// GenerateRequest.
//
// pack.Items aggregates summaries assembled from decisions / knowledge /
// procedural / skills / outcomes / reflection / behaviorrule / session read
// ports (Assemble). None of those source domains neutralise boundary-marker
// text at write time, so a payload planted in any one of them reaches the
// model unless it is neutralised here. Objective is left as-is: for MCP it is
// the caller's own goal argument from THIS SAME call, the established
// same-turn echo exemption, unlike Items, which are pulled from other
// sessions' and domains' stored rows. That exemption holds only for MCP: a
// runtime objective can come from an event or a delegated analysis, so the
// runtime loop neutralises Objective itself (internal/runtime compileContext).
// A nil pack is returned as nil; the input is never mutated.
//
// [F170-09] Summary used to be the only field handled, which was wrong:
// itemFromSessionHandoff copies session_handoffs.repo_name straight into
// Provenance["repo_name"] and set_session_handoff applies no injection
// filtering at write time, so a forged fence marker reached the model through
// a field nobody was looking at. The same holds for itemFromWorkSession and
// itemFromProject. Provenance, Item.Type / SourceTable / Reasons,
// Warning.Type / Summary and Omitted.Type / Reason are ALL neutralised now
// rather than only the ones with a demonstrated path today.
//
// Warning.Summary is a server literal since [F170-SEC-R3-02]: warnStoreErr
// emits "<source> failed" and keeps the error object in its slog line only.
// clipSafe below stays, and what it does is neutralise boundary markers and
// bound length. It does NOT redact. Redaction happens at the source, where
// the error object still exists; do not read clipSafe as the redacting
// control.
//
// Omitted.Reason is the literal "budget" at the only site that builds one
// today (scorer.go trimToBudget); it is neutralised anyway so a future
// non-literal reason does not silently become a new escape.
//
// Nil versus empty is preserved: the Pack json tags have no omitempty, so a
// nil slice is JSON null and an empty one is []. The len(...) > 0 guards keep
// that wire shape; never replace them with an unconditional make.
func NeutralizeForModel(pack *Pack) *Pack {
	// [F1204-01] single owner of context pack neutralisation (MCP + runtime).
	if pack == nil {
		return nil
	}
	out := *pack
	if len(pack.Items) > 0 {
		items := make([]Item, len(pack.Items))
		copy(items, pack.Items)
		for i := range items {
			items[i].Summary = clipSafe(items[i].Summary, ModelFieldMaxRunes)
			items[i].Type = safetext.NeutralizeBoundaryMarkers(items[i].Type)
			items[i].SourceTable = safetext.NeutralizeBoundaryMarkers(items[i].SourceTable)
			if len(items[i].Reasons) > 0 {
				items[i].Reasons = clipSafeSlice(items[i].Reasons, ModelFieldMaxRunes)
			}
			items[i].Provenance = NeutralizeProvenance(items[i].Provenance)
			// [F1127-54] Typed provenance free text; times, Stale and Layer are
			// not free text and stay as they are. [F1127-55] a reflection test
			// fails when any other string field of Item is added unhandled.
			items[i].ProvenanceInfo.SourceType = safetext.NeutralizeBoundaryMarkers(items[i].ProvenanceInfo.SourceType)
			items[i].ProvenanceInfo.SourceID = safetext.NeutralizeBoundaryMarkers(items[i].ProvenanceInfo.SourceID)
			items[i].ProvenanceInfo.Reason = safetext.NeutralizeBoundaryMarkers(items[i].ProvenanceInfo.Reason)
		}
		out.Items = items
	}
	if len(pack.Warnings) > 0 {
		warnings := make([]Warning, len(pack.Warnings))
		copy(warnings, pack.Warnings)
		for i := range warnings {
			warnings[i].Type = safetext.NeutralizeBoundaryMarkers(warnings[i].Type)
			warnings[i].Summary = clipSafe(warnings[i].Summary, ModelFieldMaxRunes)
		}
		out.Warnings = warnings
	}
	if len(pack.Omitted) > 0 {
		omitted := make([]Omitted, len(pack.Omitted))
		copy(omitted, pack.Omitted)
		for i := range omitted {
			omitted[i].Type = safetext.NeutralizeBoundaryMarkers(omitted[i].Type)
			omitted[i].Reason = clipSafe(omitted[i].Reason, ModelFieldMaxRunes)
		}
		out.Omitted = omitted
	}
	return &out
}

// NeutralizeProvenance returns a copy of prov with EVERY key and EVERY value
// boundary-marker-neutralised. nil in, nil out (an empty map and a missing map
// are different things on the wire and both are meaningful to a reader).
//
// [F170-09] Key-side neutralisation is not theatre-for-symmetry:
// encoding/json emits a map key verbatim into the response text, so a forged
// marker sitting in a KEY escapes exactly as well as one in a value. Today
// every key contextpack writes is a server literal (retrieval.go's itemFromX
// helpers), so this half is defence in depth against a future itemFromX that
// derives a key from stored text.
//
// Values are neutralised, NOT clipped: clipping a key can collapse two
// distinct keys into one and silently drop an entry, and the values here are
// short by construction (UUID strings, a repo name, a joined file list already
// bounded at write time).
func NeutralizeProvenance(prov map[string]string) map[string]string {
	if prov == nil {
		return nil
	}
	out := make(map[string]string, len(prov))
	for k, v := range prov {
		out[safetext.NeutralizeBoundaryMarkers(k)] = safetext.NeutralizeBoundaryMarkers(v)
	}
	return out
}

// clipRunes returns s capped at maxRunes, appending clipMarker if, and only
// if, s was actually shortened. Rune-based, so multi-byte text (CJK) is never
// cut mid-rune and the result is always valid UTF-8.
func clipRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + clipMarker
}

// clipSafe clips to maxRunes, strips any boundary marker the content carries,
// then clips again. Clipping first keeps the replacement scan off a huge
// input; clipping again afterwards is what makes maxRunes a hard bound,
// because one marker in the set is a rune shorter than the placeholder that
// replaces it and marker-dense content would otherwise grow back past the cap.
func clipSafe(s string, maxRunes int) string {
	return clipRunes(safetext.NeutralizeBoundaryMarkers(clipRunes(s, maxRunes)), maxRunes)
}

// clipSafeSlice applies clipSafe to every element. nil in, nil out.
func clipSafeSlice(ss []string, maxRunes int) []string {
	if ss == nil {
		return nil
	}
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = clipSafe(s, maxRunes)
	}
	return out
}
