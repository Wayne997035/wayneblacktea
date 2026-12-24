package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/procedural"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pgvector/pgvector-go"
)

// recallTestQuery is the query every stub-driven recall test below uses; the
// decision stub's rows carry it in their title because recallDecisions filters
// in Go, not in the store.
const recallTestQuery = "recallprobe"

// recallKnowledgeStub embeds the interface so only Search needs overriding.
type recallKnowledgeStub struct {
	knowledge.StoreIface
	rows []db.KnowledgeItem
}

func (k recallKnowledgeStub) Search(_ context.Context, _ string, _ int) ([]db.KnowledgeItem, error) {
	return k.rows, nil
}

// recallDecisionStub embeds the interface so only All needs overriding.
type recallDecisionStub struct {
	decision.StoreIface
	rows []db.Decision
}

func (d recallDecisionStub) All(_ context.Context, _ int32) ([]db.Decision, error) {
	return d.rows, nil
}

// recallAtomStub embeds the interface so only Search needs overriding.
type recallAtomStub struct {
	atom.StoreIface
	rows []atom.Atom
}

func (a recallAtomStub) Search(_ context.Context, _ *uuid.UUID, _ string, _ int) ([]atom.Atom, error) {
	return a.rows, nil
}

func recallPGText(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }

// newRecallStubServer returns a real (SQLite-backed) server whose three
// semantic/atom stores are replaced by stubs feeding exactly the given rows.
func newRecallStubServer(t *testing.T, k []db.KnowledgeItem, d []db.Decision, a []atom.Atom) *Server {
	t.Helper()
	s := newTestWorkSessionServer(t)
	s.knowledge = recallKnowledgeStub{StoreIface: s.knowledge, rows: k}
	s.decision = recallDecisionStub{StoreIface: s.decision, rows: d}
	s.atom = recallAtomStub{StoreIface: s.atom, rows: a}
	return s
}

// recallDecode runs recall and decodes the response into a generic map.
func recallDecode(t *testing.T, s *Server, args map[string]any) (raw string, out map[string]any) {
	t.Helper()
	res := callRecall(t, s, args)
	if res.IsError {
		t.Fatalf("recall returned an error result: %s", resultText(res))
	}
	raw = resultText(res)
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("recall response is not valid JSON: %v\n%s", err, raw)
	}
	return raw, out
}

// TestRecallBudget_Knowledge pins that recall's knowledge branch neutralises
// url, tags and heading_path, each with a DISTINCT marker family so one missed
// field cannot hide behind another's replacement.
func TestRecallBudget_Knowledge(t *testing.T) {
	// [F1203-70] A1: url/tags/heading_path/source reach recall neutralised.
	t.Parallel()
	row := db.KnowledgeItem{
		ID:          uuid.New(),
		Type:        "article",
		Title:       "plain title",
		Content:     "plain content",
		Url:         recallPGText("https://e.com/" + safetext.StoredContextMarkerEnd),
		Tags:        []string{safetext.EvidenceOutputExcerptMarkerEnd},
		HeadingPath: recallPGText("a > " + safetext.VerificationOutputMarkerEnd),
		// source is neutralised by wrapUntrustedKnowledgeItem since PR230
		// SE230-01, so the M70 mutation (skipping the wrapper) leaves it raw too.
		Source: "src " + safetext.ArchSnapshotMarkerEnd,
	}
	s := newRecallStubServer(t, []db.KnowledgeItem{row}, nil, nil)
	raw, _ := recallDecode(t, s, map[string]any{"query": recallTestQuery, "types": "semantic"})

	for field, marker := range map[string]string{
		"url":          safetext.StoredContextMarkerEnd,
		"tags":         safetext.EvidenceOutputExcerptMarkerEnd,
		"heading_path": safetext.VerificationOutputMarkerEnd,
		"source":       safetext.ArchSnapshotMarkerEnd,
	} {
		if n := strings.Count(raw, marker); n != 0 {
			t.Errorf("knowledge %s: marker %q survived %d time(s) in recall response: %s", field, marker, n, raw)
		}
	}
	if !strings.Contains(raw, safetext.BoundaryMarkerPlaceholder) {
		t.Errorf("placeholder missing, markers were not replaced: %s", raw)
	}
}

// TestRecallBudget_Atoms pins keywords/tags neutralisation (distinct families).
func TestRecallBudget_Atoms(t *testing.T) {
	// [F1203-72] A2: keywords/tags reach recall neutralised.
	t.Parallel()
	a := atom.Atom{
		ID: uuid.New(),
		// parent_table is neutralised by the builder itself (wrapUntrustedAtom
		// does not touch it), so it gets its own family and is pinned by M72s.
		ParentTable: "parent " + safetext.StoredContextMarkerEnd,
		ParentID:    uuid.New(),
		Content:     "plain atom content",
		Keywords:    []string{safetext.SessionSummaryMarkerEnd},
		Tags:        []string{safetext.ArchSnapshotMarkerEnd},
	}
	s := newRecallStubServer(t, nil, nil, []atom.Atom{a})
	raw, _ := recallDecode(t, s, map[string]any{"query": recallTestQuery, "types": "semantic"})

	for field, marker := range map[string]string{
		"keywords":     safetext.SessionSummaryMarkerEnd,
		"tags":         safetext.ArchSnapshotMarkerEnd,
		"parent_table": safetext.StoredContextMarkerEnd,
	} {
		if n := strings.Count(raw, marker); n != 0 {
			t.Errorf("atom %s: marker %q survived %d time(s) in recall response: %s", field, marker, n, raw)
		}
	}
	if !strings.Contains(raw, safetext.BoundaryMarkerPlaceholder) {
		t.Errorf("placeholder missing, markers were not replaced: %s", raw)
	}
}

// TestRecallBudget_Decisions pins that every decision free-text field (each
// with a different marker family) and source reach recall neutralised, and
// that the hidden audit fields are not serialised.
func TestRecallBudget_Decisions(t *testing.T) {
	// [F1203-71] A3: decision free text neutralised, no actor/confirmed keys.
	t.Parallel()
	dec := db.Decision{
		ID:               uuid.New(),
		Title:            recallTestQuery + " " + safetext.EvidenceOutputExcerptMarkerEnd,
		Context:          "ctx " + safetext.VerificationOutputMarkerEnd,
		Decision:         "do " + safetext.SessionSummaryMarkerEnd,
		Rationale:        "why " + safetext.StoredContextMarkerStart,
		Alternatives:     recallPGText("alt " + safetext.ArchSnapshotMarkerStart),
		Source:           "auto " + safetext.StoredContextMarkerEnd,
		ActorSessionID:   recallPGText("actor-session"),
		ConfirmedByHuman: true,
	}
	s := newRecallStubServer(t, nil, []db.Decision{dec}, nil)
	raw, out := recallDecode(t, s, map[string]any{"query": recallTestQuery, "types": "semantic"})

	for _, m := range safetext.BoundaryMarkers() {
		if n := strings.Count(raw, m); n != 0 {
			t.Errorf("marker %q survived %d time(s) in recall response: %s", m, n, raw)
		}
	}
	if !strings.Contains(raw, safetext.BoundaryMarkerPlaceholder) {
		t.Errorf("placeholder missing, markers were not replaced: %s", raw)
	}
	semantic, _ := out["semantic"].(map[string]any)
	rows, _ := semantic["decisions"].([]any)
	if len(rows) != 1 {
		t.Fatalf("decision fixture did not reach the response (rows=%d): %s", len(rows), raw)
	}
	for _, hidden := range []string{"actor_session_id", "confirmed_by_human"} {
		if recallHasKey(rows[0], hidden) {
			t.Errorf("decision item carries hidden key %q: %s", hidden, raw)
		}
	}
}

// recallHasKey reports whether key appears as a map key at any depth of v.
func recallHasKey(v any, key string) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			if k == key || recallHasKey(child, key) {
				return true
			}
		}
	case []any:
		for _, child := range x {
			if recallHasKey(child, key) {
				return true
			}
		}
	}
	return false
}

// TestRecallBudget_EmbeddingAbsent pins that no embedding key reaches the
// caller: PG decisions carry embedding bytes, knowledge a vector.
func TestRecallBudget_EmbeddingAbsent(t *testing.T) {
	// [F1203-70] A4 (knowledge half): knowledge exposes no embedding key.
	// [F1203-71] A4 (decisions half): decisions expose no embedding key either.
	t.Parallel()
	dec := db.Decision{
		ID:        uuid.New(),
		Title:     recallTestQuery + " decision",
		Context:   "ctx",
		Decision:  "do it",
		Rationale: "because",
		Embedding: make([]byte, 4096),
	}
	k := db.KnowledgeItem{
		ID:        uuid.New(),
		Type:      "article",
		Title:     "t",
		Content:   "c",
		Embedding: pgvector.NewVector([]float32{0.25, 0.5, 0.75}),
	}
	s := newRecallStubServer(t, []db.KnowledgeItem{k}, []db.Decision{dec}, nil)
	raw, out := recallDecode(t, s, map[string]any{"query": recallTestQuery, "types": "semantic"})

	semantic, ok := out["semantic"].(map[string]any)
	if !ok {
		t.Fatalf("semantic branch missing: %s", raw)
	}
	if rows, _ := semantic["decisions"].([]any); len(rows) != 1 {
		t.Fatalf("decision fixture did not reach the response (rows=%d): %s", len(rows), raw)
	}
	if rows, _ := semantic["knowledge"].([]any); len(rows) != 1 {
		t.Fatalf("knowledge fixture did not reach the response (rows=%d): %s", len(rows), raw)
	}
	if recallHasKey(out, "embedding") {
		t.Errorf("recall response carries an \"embedding\" key: %s", raw)
	}
}

// recallProcStub embeds the interface so only Query needs overriding.
type recallProcStub struct {
	procedural.StoreIface
	rows []procedural.ProceduralMemory
}

func (p recallProcStub) Query(_ context.Context, _ procedural.QueryFilter) ([]procedural.ProceduralMemory, error) {
	return p.rows, nil
}

// recallFixtureRows holds n rows per branch whose large free-text field is the
// given body (callers pass a repeated rune, so no boundary marker can appear).
type recallFixtureRows struct {
	k []db.KnowledgeItem
	d []db.Decision
	a []atom.Atom
	p []procedural.ProceduralMemory
}

func newRecallFixtureRows(n int, body string) recallFixtureRows {
	var f recallFixtureRows
	for i := 0; i < n; i++ {
		f.k = append(f.k, db.KnowledgeItem{ID: uuid.New(), Type: "article", Title: "kt", Content: body})
		f.d = append(f.d, db.Decision{
			ID: uuid.New(), Title: recallTestQuery + " dt", Context: "c", Decision: "d", Rationale: body,
		})
		f.a = append(f.a, atom.Atom{ID: uuid.New(), ParentTable: "pt", ParentID: uuid.New(), Content: body})
		f.p = append(f.p, procedural.ProceduralMemory{ID: uuid.New(), Title: "pt", WhenToUse: "w", ApproachMD: body})
	}
	return f
}

// newRecallFullServer feeds all four stubbed branches plus one real handoff.
func newRecallFullServer(t *testing.T, f recallFixtureRows) *Server {
	t.Helper()
	s := newRecallStubServer(t, f.k, f.d, f.a)
	s.procedural = recallProcStub{StoreIface: s.procedural, rows: f.p}
	res := callSetSessionHandoff(t, s, map[string]any{
		"intent":          recallTestQuery + " continue",
		"context_summary": "summary",
		"repo_name":       "wayneblacktea",
	})
	if res.IsError {
		t.Fatalf("set_session_handoff failed: %s", resultText(res))
	}
	return s
}

// recallBranchRows returns the five branch values of a decoded response.
func recallBranchRows(t *testing.T, out map[string]any) map[string][]any {
	t.Helper()
	sem, _ := out["semantic"].(map[string]any)
	got := map[string][]any{}
	for name, v := range map[string]any{
		"episodic":   out["episodic"],
		"knowledge":  sem["knowledge"],
		"decisions":  sem["decisions"],
		"procedural": out["procedural"],
		"atoms":      out["atoms"],
	} {
		rows, ok := v.([]any)
		if !ok {
			t.Fatalf("branch %s is not a JSON array (got %T)", name, v)
		}
		got[name] = rows
	}
	return got
}

// TestRecallBudget_AllBranchesSaturated pins the aggregate cap: every branch
// full of 20000-rune bodies still yields a response within the budget, with an
// explicit truncation signal.
func TestRecallBudget_AllBranchesSaturated(t *testing.T) {
	// [F1203-73] A5: whole response fits recallRuneBudget, truncation is explicit.
	t.Parallel()
	s := newRecallFullServer(t, newRecallFixtureRows(5, strings.Repeat("x", 20000)))
	raw, out := recallDecode(t, s, map[string]any{"query": recallTestQuery})

	if n := utf8.RuneCountInString(raw); n > recallRuneBudget {
		t.Errorf("response is %d runes, over recallRuneBudget %d", n, recallRuneBudget)
	}
	if out["truncated_by_budget"] != true {
		t.Errorf("truncated_by_budget = %v, want true", out["truncated_by_budget"])
	}
	if notice, _ := out["budget_notice"].(string); notice == "" {
		t.Errorf("budget_notice missing or empty: %v", out["budget_notice"])
	}
	recallBranchRows(t, out) // every branch key present as an array
}

// TestRecallBudget_UnderBudgetUntouched pins that a small response is passed
// through as-is: same rows, no notice.
func TestRecallBudget_UnderBudgetUntouched(t *testing.T) {
	// [F1203-73] A6: nothing is dropped and no notice appears under budget.
	t.Parallel()
	body := strings.Repeat("y", 500)
	f := newRecallFixtureRows(1, body)
	s := newRecallFullServer(t, f)
	raw, out := recallDecode(t, s, map[string]any{"query": recallTestQuery})

	rows := recallBranchRows(t, out)
	for name, want := range map[string]int{"episodic": 1, "knowledge": 1, "decisions": 1, "procedural": 1, "atoms": 1} {
		if len(rows[name]) != want {
			t.Errorf("branch %s has %d rows, want %d: %s", name, len(rows[name]), want, raw)
		}
	}
	for name, field := range map[string]string{
		"knowledge": "content", "decisions": "rationale", "procedural": "approach_md", "atoms": "content",
	} {
		row, _ := rows[name][0].(map[string]any)
		if row[field] != body {
			t.Errorf("branch %s field %s was altered", name, field)
		}
	}
	if out["truncated_by_budget"] != false {
		t.Errorf("truncated_by_budget = %v, want false", out["truncated_by_budget"])
	}
	if _, present := out["budget_notice"]; present {
		t.Errorf("budget_notice present under budget: %s", raw)
	}
}

// TestRecallBudget_CJK pins the unit: runes, not bytes. The fixture is 5
// knowledge + 5 atom rows of 3000 three-byte runes each (30000 runes in total,
// more than the budget, each row far below it). Counting bytes would keep only
// about a third of the budget, which the lower bound catches.
func TestRecallBudget_CJK(t *testing.T) {
	// [F1203-73] A7: a CJK response is trimmed by rune count, not by byte count.
	t.Parallel()
	body := strings.Repeat("字", 3000)
	f := newRecallFixtureRows(5, body)
	s := newRecallStubServer(t, f.k, nil, f.a)
	raw, out := recallDecode(t, s, map[string]any{"query": recallTestQuery, "types": "semantic"})

	n := utf8.RuneCountInString(raw)
	if n > recallRuneBudget || n < recallRuneBudget/2 {
		t.Errorf("response is %d runes, want within [%d, %d]", n, recallRuneBudget/2, recallRuneBudget)
	}
	if out["truncated_by_budget"] != true {
		t.Errorf("truncated_by_budget = %v, want true", out["truncated_by_budget"])
	}
}

// TestRecallBudget_OversizeSingleRowDropped pins that there is no keep-the-first
// -row exemption: a lone 19000-rune decision is dropped and reported.
func TestRecallBudget_OversizeSingleRowDropped(t *testing.T) {
	// [F1203-73] A8: a single row larger than the budget is dropped, not kept.
	t.Parallel()
	f := newRecallFixtureRows(1, strings.Repeat("z", 19000))
	s := newRecallStubServer(t, nil, f.d, nil)
	raw, out := recallDecode(t, s, map[string]any{"query": recallTestQuery, "types": "semantic"})

	if n := utf8.RuneCountInString(raw); n > recallRuneBudget {
		t.Errorf("response is %d runes, over recallRuneBudget %d", n, recallRuneBudget)
	}
	if rows := recallBranchRowsSemantic(t, out)["decisions"]; len(rows) != 0 {
		t.Errorf("oversize decision was kept (%d rows)", len(rows))
	}
	if notice, _ := out["budget_notice"].(string); !strings.Contains(notice, "decisions=1") {
		t.Errorf("budget_notice does not report decisions=1: %q", notice)
	}
}

// recallBranchRowsSemantic decodes only the semantic pair.
func recallBranchRowsSemantic(t *testing.T, out map[string]any) map[string][]any {
	t.Helper()
	sem, ok := out["semantic"].(map[string]any)
	if !ok {
		t.Fatalf("semantic branch missing: %v", out)
	}
	got := map[string][]any{}
	for _, name := range []string{"knowledge", "decisions"} {
		rows, ok := sem[name].([]any)
		if !ok {
			t.Fatalf("semantic.%s is not a JSON array (got %T)", name, sem[name])
		}
		got[name] = rows
	}
	return got
}

// TestRecallBudget_NoticeHasNoStoredText pins that budget_notice never carries
// the text of an omitted row.
func TestRecallBudget_NoticeHasNoStoredText(t *testing.T) {
	// [F1203-73] A9: the notice is constants and integers only.
	t.Parallel()
	const titleMark = "SECRETTITLEMARK"
	f := newRecallFixtureRows(2, strings.Repeat("q", 19000))
	for i := range f.d {
		f.d[i].Title = recallTestQuery + " " + titleMark
	}
	s := newRecallStubServer(t, nil, f.d, nil)
	raw, out := recallDecode(t, s, map[string]any{"query": recallTestQuery, "types": "semantic"})

	notice, _ := out["budget_notice"].(string)
	if notice == "" {
		t.Fatalf("fixture did not trigger truncation: %s", raw)
	}
	for _, leaked := range []string{titleMark, recallTestQuery, "qqqq"} {
		if strings.Contains(notice, leaked) {
			t.Errorf("budget_notice leaks stored text %q: %s", leaked, notice)
		}
	}
}

// TestRecallBudget_NoMatchAllBranchesEmpty pins that a no-match query yields
// [] (never null) in every branch and no truncation.
func TestRecallBudget_NoMatchAllBranchesEmpty(t *testing.T) {
	// [F1203-73] A10: empty branches serialise as [] and are not flagged truncated.
	t.Parallel()
	s := newRecallStubServer(t, nil, nil, nil)
	raw, out := recallDecode(t, s, map[string]any{"query": recallTestQuery})

	for _, want := range []string{
		`"episodic":[]`, `"knowledge":[]`, `"decisions":[]`, `"procedural":[]`, `"atoms":[]`,
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("response lacks %s: %s", want, raw)
		}
	}
	if out["truncated_by_budget"] != false {
		t.Errorf("truncated_by_budget = %v, want false", out["truncated_by_budget"])
	}
}

// TestRecallBudget_UnknownBranchTypeFailsClosed pins that a branch whose
// dynamic type the budget code does not know is emptied, not passed through.
func TestRecallBudget_UnknownBranchTypeFailsClosed(t *testing.T) {
	// [F1203-73] fail-closed: unknown branch type is dropped whole and serialises as [].
	t.Parallel()
	big := []string{strings.Repeat("u", recallRuneBudget), "tail"}
	result := map[string]any{"atoms": big}
	got := enforceRecallRuneBudget(result, recallRuneBudget)

	b, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	if n := utf8.RuneCount(b); n > recallRuneBudget {
		t.Errorf("result is %d runes, over recallRuneBudget %d", n, recallRuneBudget)
	}
	if got["truncated_by_budget"] != true {
		t.Errorf("truncated_by_budget = %v, want true", got["truncated_by_budget"])
	}
	atomsJSON, err := json.Marshal(got["atoms"])
	if err != nil {
		t.Fatalf("marshal atoms: %v", err)
	}
	if string(atomsJSON) != "[]" {
		t.Errorf("atoms serialised as %s, want []", atomsJSON)
	}
}

// TestRecallBudget_UnknownSemanticShapeFailsClosed pins that a semantic value
// that is not the expected map is replaced by two empty branches and reported,
// not passed through.
func TestRecallBudget_UnknownSemanticShapeFailsClosed(t *testing.T) {
	// [F1203-73] unknown semantic shape: replaced by empty knowledge/decisions and counted.
	t.Parallel()
	result := map[string]any{"semantic": "an unexpected scalar", "atoms": []any{}}
	got := enforceRecallRuneBudget(result, recallRuneBudget)

	semJSON, err := json.Marshal(got["semantic"])
	if err != nil {
		t.Fatalf("marshal semantic: %v", err)
	}
	if want := `{"decisions":[],"knowledge":[]}`; string(semJSON) != want {
		t.Errorf("semantic serialised as %s, want %s", semJSON, want)
	}
	if got["truncated_by_budget"] != true {
		t.Errorf("truncated_by_budget = %v, want true", got["truncated_by_budget"])
	}
	if notice, _ := got["budget_notice"].(string); !strings.Contains(notice, "knowledge=1") {
		t.Errorf("budget_notice does not report knowledge=1: %q", notice)
	}
}

// TestRecallBudget_EnvelopeOverBudgetTerminates pins the empty-everything
// fallback: when no branch has a row left to drop yet the response is still over
// budget, enforceRecallRuneBudget returns (it does not loop or index a missing
// victim), leaves every branch as [] and reports nothing omitted.
func TestRecallBudget_EnvelopeOverBudgetTerminates(t *testing.T) {
	// [F1203-73] fallback: nothing droppable and still over budget ends the loop.
	t.Parallel()
	result := map[string]any{
		"atoms":    []recallAtomItem{},
		"semantic": map[string]any{"knowledge": []recallKnowledgeItem{}, "decisions": []recallDecisionItem{}},
	}
	const tinyBudget = 5
	got := enforceRecallRuneBudget(result, tinyBudget)

	b, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	for _, want := range []string{`"atoms":[]`, `"knowledge":[]`, `"decisions":[]`, `"truncated_by_budget":false`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("response lacks %s: %s", want, b)
		}
	}
}
