package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v3/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v3/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v3/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/google/uuid"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
)

// newAtomizeServer builds a minimal *Server for launchAtomize tests.
// It uses a real SQLite bundle so s.atomizer and s.atom are non-nil
// (launchAtomize returns early if either is nil), then overwrites atomizeFn
// with a test fake.
func newAtomizeServer(t *testing.T) *Server {
	t.Helper()
	dbPath := newMigratedSQLitePath(t, "atomize-test.db")
	stores, err := storage.NewServerStores(context.Background(), storage.FactoryConfig{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
	})
	if err != nil {
		t.Fatalf("NewServerStores: %v", err)
	}
	t.Cleanup(func() { _ = stores.Close() })

	srv, err := New(stores)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// New() sets atomizer to ai.NewAtomizer() which requires CLAUDE_API_KEY.
	// We only need a non-nil sentinel to pass the nil guard in launchAtomize;
	// the real network call is replaced by atomizeFn below.
	if srv.atomizer == nil {
		srv.atomizer = &ai.Atomizer{}
	}
	return srv
}

// TestLaunchAtomize_ConcurrencyAndRace verifies that the 5-slot atomizeSem
// semaphore enforces the concurrency limit and that there is no data race.
//
// Design note: launchAtomize uses a non-blocking select — goroutines that
// cannot immediately acquire a slot are dropped (logged and discarded).
// With 15 goroutines and a 5-slot semaphore the peak concurrent count must
// never exceed 5.
func TestLaunchAtomize_ConcurrencyAndRace(t *testing.T) {
	t.Parallel()
	const (
		semCap     = 5
		goroutines = 15
		fakeSleep  = 10 * time.Millisecond
	)

	srv := newAtomizeServer(t)

	// Replace the 5-slot semaphore so we know the exact capacity under test.
	srv.atomizeSem = make(chan struct{}, semCap)

	var (
		currentConcurrent atomic.Int64 // goroutines currently inside fake
		maxConcurrent     atomic.Int64 // high-water mark
		entered           atomic.Int64 // total invocations that got the slot
	)

	// fakeFn replaces atomizeAndPersist; it has no real LLM/DB calls.
	fakeFn := func(
		_ context.Context,
		_ *ai.Atomizer,
		_ atom.StoreIface,
		_ *uuid.UUID,
		_ string,
		_ uuid.UUID,
		_ string,
	) {
		cur := currentConcurrent.Add(1)
		// Update high-water mark atomically.
		for {
			old := maxConcurrent.Load()
			if cur <= old {
				break
			}
			if maxConcurrent.CompareAndSwap(old, cur) {
				break
			}
		}
		entered.Add(1)
		time.Sleep(fakeSleep) // hold slot long enough for goroutines to overlap
		currentConcurrent.Add(-1)
	}
	srv.atomizeFn = fakeFn

	// Dispatch 15 goroutines all trying to call launchAtomize simultaneously.
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range goroutines {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start // release all at once
			srv.launchAtomize("test_table", uuid.New(), "payload")
		}(i)
	}
	close(start) // release all goroutines simultaneously
	wg.Wait()    // wait for launchAtomize calls to return (they are non-blocking)

	// The background goroutines launched by launchAtomize are still running.
	// Drain the semaphore: wait until all slots are free again (== all
	// background goroutines have exited).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(srv.atomizeSem) == 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}

	got := maxConcurrent.Load()
	if got > semCap {
		t.Errorf("peak concurrent goroutines = %d; want <= %d (semaphore cap)",
			got, semCap)
	}
	if got == 0 && entered.Load() == 0 {
		t.Error("no goroutine ever entered fakeFn; test did not exercise the semaphore path")
	}
	t.Logf("peak concurrent = %d / %d cap; total entered = %d / %d goroutines",
		got, semCap, entered.Load(), goroutines)
}

// TestLaunchAtomize_NilGuard verifies that launchAtomize returns immediately
// when atomizer or atom store is nil, without spawning any goroutine.
func TestLaunchAtomize_NilGuard(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		nilField string
	}{
		{"nil atomizer", "atomizer"},
		{"nil atom store", "atom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newAtomizeServer(t)
			var called atomic.Bool
			srv.atomizeFn = func(_ context.Context, _ *ai.Atomizer, _ atom.StoreIface, _ *uuid.UUID, _ string, _ uuid.UUID, _ string) {
				called.Store(true)
			}
			switch tc.nilField {
			case "atomizer":
				srv.atomizer = nil
			case "atom":
				srv.atom = nil
			}
			srv.launchAtomize("t", uuid.New(), "text")
			// Give any erroneously-spawned goroutine a chance to run.
			time.Sleep(20 * time.Millisecond)
			if called.Load() {
				t.Errorf("atomizeFn was called despite nil %s", tc.nilField)
			}
		})
	}
}

// TestLaunchAtomize_SemDrop verifies that when all semaphore slots are held,
// additional launchAtomize calls are silently dropped (not queued).
func TestLaunchAtomize_SemDrop(t *testing.T) {
	t.Parallel()
	const semCap = 5

	srv := newAtomizeServer(t)
	srv.atomizeSem = make(chan struct{}, semCap)

	// Pre-fill the semaphore so every launchAtomize call hits the default branch.
	for i := range semCap {
		srv.atomizeSem <- struct{}{}
		_ = i
	}

	var called atomic.Int64
	release := make(chan struct{})
	srv.atomizeFn = func(_ context.Context, _ *ai.Atomizer, _ atom.StoreIface, _ *uuid.UUID, _ string, _ uuid.UUID, _ string) {
		called.Add(1)
		<-release // block indefinitely until we release
	}

	// All 5 slots pre-occupied — these calls should be dropped immediately.
	for range 5 {
		srv.launchAtomize("t", uuid.New(), "text")
	}
	time.Sleep(20 * time.Millisecond)

	close(release) // unblock any goroutines that somehow got in
	// Drain the semaphore.
	for len(srv.atomizeSem) > 0 {
		<-srv.atomizeSem
	}

	if n := called.Load(); n != 0 {
		t.Errorf("atomizeFn called %d times; want 0 (semaphore was full)", n)
	}
}

// ---------------------------------------------------------------------------
// promote_atom_to_knowledge: MAJOR-1 (consolidated guard) + MAJOR-3 (rune-aware)
// ---------------------------------------------------------------------------

// newPromoteServer builds a minimal *Server backed by a real SQLite DB for
// promote_atom_to_knowledge tests. atom + proposal stores are wired; atomizer
// is nil (not needed for promote path).
func newPromoteServer(t *testing.T) (*Server, *wbtsqlite.DB) {
	t.Helper()
	db, err := wbtsqlite.Open(context.Background(), newMigratedSQLitePath(t, "promote-atom.db"), "")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	atomStore := wbtsqlite.NewAtomStore(db)
	proposalStore := wbtsqlite.NewProposalStore(db)

	srv := &Server{
		atom:       atomStore,
		proposal:   proposalStore,
		atomizeSem: make(chan struct{}, 5),
	}
	return srv, db
}

// insertAtomFixture inserts a memory_atoms row directly so promote tests can
// control digest_status precisely without going through the full atomize path.
func insertAtomFixture(t *testing.T, db *wbtsqlite.DB, content string, tags []string, digestStatus string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	parentID := uuid.New()
	// Encode tags as JSON array.
	tagsJSON := `["` + strings.Join(tags, `","`) + `"]`
	err := db.ExecContext(
		context.Background(),
		`INSERT INTO memory_atoms (id, parent_table, parent_id, content, keywords, tags, digest_status, created_at)
		 VALUES (?, 'test', ?, ?, '[]', ?, ?, datetime('now'))`,
		id.String(), parentID.String(), content, tagsJSON, digestStatus,
	)
	if err != nil {
		t.Fatalf("insertAtomFixture: %v", err)
	}
	return id
}

func callPromoteAtom(t *testing.T, s *Server, atomID string) *mcpmsg.CallToolResult {
	t.Helper()
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = map[string]any{"atom_id": atomID}
	r, err := s.handlePromoteAtomToKnowledge(context.Background(), req)
	if err != nil {
		t.Fatalf("handlePromoteAtomToKnowledge Go error: %v", err)
	}
	return r
}

// TestPromoteAtom_RejectsNonConsolidated verifies that MAJOR-1 fix works:
// atoms with digest_status != "consolidated" are rejected with a clear error.
func TestPromoteAtom_RejectsNonConsolidated(t *testing.T) {
	t.Parallel()
	s, db := newPromoteServer(t)

	cases := []struct {
		status string
	}{
		{"pending"},
		{"done"},
		{"failed"},
		{"promoted"},
	}
	// Long content + 2 tags to pass quality gate; only status should block.
	content := strings.Repeat("x", 100)
	tags := []string{"tag1", "tag2"}

	for _, tc := range cases {
		t.Run("status_"+tc.status, func(t *testing.T) {
			id := insertAtomFixture(t, db, content, tags, tc.status)
			r := callPromoteAtom(t, s, id.String())
			if !r.IsError {
				t.Errorf("status=%q: expected IsError=true, got false", tc.status)
			}
			text := resultText(r)
			if !strings.Contains(text, "consolidated") {
				t.Errorf("status=%q: error should mention 'consolidated', got: %s", tc.status, text)
			}
		})
	}
}

// TestPromoteAtom_AcceptsConsolidated verifies that a consolidated atom with
// sufficient content and tags is promoted successfully (MAJOR-1 happy path).
func TestPromoteAtom_AcceptsConsolidated(t *testing.T) {
	t.Parallel()
	s, db := newPromoteServer(t)
	content := strings.Repeat("knowledge content for promotion ", 3)
	id := insertAtomFixture(t, db, content, []string{"go", "testing"}, "consolidated")

	r := callPromoteAtom(t, s, id.String())
	if r.IsError {
		t.Fatalf("expected success for consolidated atom, got error: %s", resultText(r))
	}
	text := resultText(r)
	if !strings.Contains(text, "pending") {
		t.Errorf("response should indicate proposal status=pending, got: %s", text)
	}
}

// TestPromoteAtom_RuneAwareContentLength verifies MAJOR-3: a CJK atom whose
// byte length >= 80 but rune count < 80 is correctly rejected by the quality gate.
func TestPromoteAtom_RuneAwareContentLength(t *testing.T) {
	t.Parallel()
	s, db := newPromoteServer(t)
	// Each CJK character is 3 UTF-8 bytes but 1 rune.
	// 27 runes × 3 bytes = 81 bytes but only 27 runes → must be rejected.
	cjkContent := strings.Repeat("測", 27)
	if len(cjkContent) < 80 {
		t.Fatalf("test setup: expected byte length >= 80, got %d", len(cjkContent))
	}
	id := insertAtomFixture(t, db, cjkContent, []string{"tag1", "tag2"}, "consolidated")

	r := callPromoteAtom(t, s, id.String())
	if !r.IsError {
		t.Fatalf("expected content-too-short error for 27 CJK runes, got success")
	}
	if !strings.Contains(resultText(r), "runes") {
		t.Errorf("error should mention runes, got: %s", resultText(r))
	}
}

// TestPromoteAtom_RuneAwareTitleTruncation verifies MAJOR-3: a CJK atom with
// sufficient rune count has its title truncated at rune boundary (no panic,
// valid UTF-8).
func TestPromoteAtom_RuneAwareTitleTruncation(t *testing.T) {
	t.Parallel()
	s, db := newPromoteServer(t)
	// 100 CJK runes — well above the 80-rune minimum; title must be 80 runes.
	content := strings.Repeat("漢", 100)
	id := insertAtomFixture(t, db, content, []string{"cjk", "test"}, "consolidated")

	r := callPromoteAtom(t, s, id.String())
	if r.IsError {
		t.Fatalf("expected success for 100-rune CJK atom, got error: %s", resultText(r))
	}
}

// TestClipSafeSlice_NilInYieldsNilOut pins F981-04's behaviour-change
// decision (ticket ff812f80): clipSafeSlice absorbed the nil early-return
// from tools_skill.go's and tools_procedural.go's now-deleted per-type
// variants, so nil in now yields nil out (JSON null) instead of the
// pre-merge []string{} (JSON []). No direct unit test existed on any of the
// three pre-merge functions — this is new coverage, not a renamed existing
// test.
func TestClipSafeSlice_NilInYieldsNilOut(t *testing.T) {
	t.Parallel()
	got := clipSafeSlice(nil, 10)
	if got != nil {
		t.Fatalf("clipSafeSlice(nil, 10) = %#v, want nil", got)
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if string(b) != nullStr {
		t.Errorf("json.Marshal(clipSafeSlice(nil, 10)) = %s, want %s", b, nullStr)
	}
}

// TestClipSafeSlice_RuneSafeClip verifies clipSafeSlice clips each element at
// a rune boundary (delegates to clipSafe per-element, tools_context.go:200),
// matching the pre-merge clipSafeSlice's own behaviour-freeze contract —
// F981-04. "héllo" (5 runes) exceeds maxRunes=3 so clipSafe truncates to its
// first 3 runes and appends safetext.ClipMarker (U+2026, tools_context.go:166); "x"
// (1 rune) is under the cap and passes through unchanged — this is clipSafe's
// documented contract, not something this merge changes.
func TestClipSafeSlice_RuneSafeClip(t *testing.T) {
	t.Parallel()
	got := clipSafeSlice([]string{"héllo", "x"}, 3)
	want := []string{"hél" + safetext.ClipMarker, "x"}
	if len(got) != len(want) {
		t.Fatalf("clipSafeSlice length = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("clipSafeSlice[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestClipSafeSlice_EmptyNonNilStaysEmpty pins the non-nil empty-slice case
// distinctly from TestClipSafeSlice_NilInYieldsNilOut: a non-nil, zero-length
// []string{} must stay a non-nil []string{} (JSON []), not be folded into the
// nil early-return above it — F981-04.
func TestClipSafeSlice_EmptyNonNilStaysEmpty(t *testing.T) {
	t.Parallel()
	got := clipSafeSlice([]string{}, 10)
	if got == nil {
		t.Fatal("clipSafeSlice([]string{}, 10) = nil, want non-nil empty slice")
	}
	if len(got) != 0 {
		t.Errorf("clipSafeSlice([]string{}, 10) length = %d, want 0", len(got))
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if string(b) != "[]" {
		t.Errorf("json.Marshal(clipSafeSlice([]string{}, 10)) = %s, want []", b)
	}
}

// TestF1207_04_SearchAtomsClipsContent: an atom with 6000 runes of content
// comes back clipped to 800 runes plus one visible clip marker, row kept.
// [F1207-04]
func TestF1207_04_SearchAtomsClipsContent(t *testing.T) {
	t.Parallel()
	rows := []atom.Atom{{ID: uuid.New(), Content: strings.Repeat("原", 6000)}, {ID: uuid.New(), Content: "short"}}
	s := &Server{atom: recallAtomStub{rows: rows}}

	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = map[string]any{"query": "q"}
	res, err := s.handleSearchAtoms(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSearchAtoms: %v", err)
	}
	var out []struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
		t.Fatalf("unmarshal: %v (%.200s)", err, resultText(res))
	}
	if len(out) != 2 {
		t.Fatalf("got %d rows, want 2 (no row may be dropped)", len(out))
	}
	// Literal on purpose: the requirement is an 800-rune clip. Comparing with
	// searchContentMaxRunes would move with the constant and pin nothing.
	if n := utf8.RuneCountInString(out[0].Content); n > 801 {
		t.Errorf("content is %d runes, want <= 801 (800 + 1 clip marker)", n)
	}
	if !strings.HasSuffix(out[0].Content, safetext.ClipMarker) {
		t.Error("clipped atom content has no visible clip marker")
	}
	if out[1].Content != "short" {
		t.Errorf("short content altered: %q", out[1].Content)
	}
}

// [F1211-23] a link type outside the allow-list is model text: the link is
// dropped and only its length is logged. Must not run in parallel (swaps the
// default slog handler).
func TestPersistLinks_InvalidLinkTypeLogsLengthOnly(t *testing.T) {
	const sentinel = "SENTINEL-LINK-TYPE"
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	// A nil store proves the link is dropped before any write.
	persistLinks(context.Background(), nil, []uuid.UUID{uuid.New(), uuid.New()},
		[]ai.LinkCandidate{{FromIdx: 0, ToIdx: 1, LinkType: sentinel, Confidence: 0.5}})

	out := buf.String()
	if !strings.Contains(out, "invalid link_type from LLM") || !strings.Contains(out, "link_type_len=18") {
		t.Errorf("log lacks the dropped-link warning with its length: %s", out)
	}
	if strings.Contains(out, sentinel) {
		t.Errorf("log carries model text: %s", out)
	}
}

// p230aAtomStore is a recording atom.StoreIface for the F1213-03 test.
type p230aAtomStore struct {
	mu    sync.Mutex
	added []atom.AddAtomParams
}

var _ atom.StoreIface = (*p230aAtomStore)(nil)

func (s *p230aAtomStore) AddAtom(_ context.Context, p atom.AddAtomParams) (*atom.Atom, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.added = append(s.added, p)
	return &atom.Atom{ID: uuid.New()}, nil
}
func (s *p230aAtomStore) AddLink(context.Context, atom.AddLinkParams) error { return nil }
func (s *p230aAtomStore) ListByParent(context.Context, string, uuid.UUID) ([]atom.Atom, error) {
	return nil, nil
}

func (s *p230aAtomStore) Traverse(context.Context, uuid.UUID, int) (*atom.TraverseResult, error) {
	return &atom.TraverseResult{}, nil
}

func (s *p230aAtomStore) Search(context.Context, *uuid.UUID, string, int) ([]atom.Atom, error) {
	return nil, nil
}

func (s *p230aAtomStore) SearchText(context.Context, *uuid.UUID, string, int) ([]atom.Atom, error) {
	return nil, nil
}
func (s *p230aAtomStore) PruneAtoms(context.Context, time.Time) (int64, error) { return 0, nil }
func (s *p230aAtomStore) SetDigestStatus(context.Context, uuid.UUID, string, string) error {
	return nil
}

func (s *p230aAtomStore) CountByDigestStatus(context.Context, *uuid.UUID, string) (int64, error) {
	return 0, nil
}

func (s *p230aAtomStore) ListByDigestStatus(context.Context, *uuid.UUID, string, int) ([]atom.Atom, error) {
	return nil, nil
}
func (s *p230aAtomStore) CountTotal(context.Context, *uuid.UUID) (int64, error) { return 0, nil }

// p230aAtomizerFor points ai.NewAtomizer at a fake Anthropic server whose single
// text block is text (fake key, fake server; no real API call).
func p230aAtomizerFor(t *testing.T, text string) *ai.Atomizer {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"id": "msg_test", "type": "message", "role": "assistant", "model": "claude-haiku-4-5",
		"content":     []map[string]any{{"type": "text", "text": text}},
		"stop_reason": "end_turn", "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 1, "output_tokens": 1},
	})
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("CLAUDE_API_KEY", "k")
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	return ai.NewAtomizer()
}

// [F1213-03] model-emitted keywords and tags are redacted before persist; clean
// values and nil slices are left as they are.
func TestAtomizeAndPersist_RedactsKeywordsAndTags(t *testing.T) {
	tokK := "ghp_" + strings.Repeat("a", 30)
	tokT := "ghp_" + strings.Repeat("b", 30)
	reply := `{"atoms":[` +
		`{"content":"c","keywords":["` + tokK + `","go","` + tokK + `"],"tags":["` + tokT + `","ops","` + tokT + `"]},` +
		`{"content":"d"}],"links":[]}`
	store := &p230aAtomStore{}
	atomizeAndPersist(context.Background(), p230aAtomizerFor(t, reply), store, nil, "skills", uuid.New(), "text")

	if len(store.added) != 2 {
		t.Fatalf("AddAtom calls = %d, want 2", len(store.added))
	}
	first, second := store.added[0], store.added[1]
	// Credentials sit first and last, so redacting only one position fails.
	const masked = "[REDACTED:github-token]"
	if want := []string{masked, "go", masked}; !slices.Equal(first.Keywords, want) {
		t.Errorf("Keywords = %v, want %v", first.Keywords, want)
	}
	if want := []string{masked, "ops", masked}; !slices.Equal(first.Tags, want) {
		t.Errorf("Tags = %v, want %v", first.Tags, want)
	}
	if second.Keywords != nil || second.Tags != nil {
		t.Errorf("nil keywords/tags changed: %v / %v", second.Keywords, second.Tags)
	}
}

// [F1213-03] The stored row is redacted even when the candidate arrives raw,
// so the write stays safe if a producer ever forgets its own redaction.
func TestAtomParams_RedactsRawCandidate(t *testing.T) {
	tok := "ghp_" + strings.Repeat("a", 30)
	const masked = "[REDACTED:github-token]"
	ws, parent := uuid.New(), uuid.New()
	got := atomParams(&ws, "skills", parent, ai.AtomCandidate{
		Content: "key " + tok, Keywords: []string{tok, "go", tok}, Tags: []string{tok, "ops", tok},
	})
	if got.Content != "key "+masked {
		t.Errorf("Content = %q, want %q", got.Content, "key "+masked)
	}
	if want := []string{masked, "go", masked}; !slices.Equal(got.Keywords, want) {
		t.Errorf("Keywords = %v, want %v", got.Keywords, want)
	}
	if want := []string{masked, "ops", masked}; !slices.Equal(got.Tags, want) {
		t.Errorf("Tags = %v, want %v", got.Tags, want)
	}
	if got.WorkspaceID != &ws || got.ParentTable != "skills" || got.ParentID != parent {
		t.Errorf("row identity changed: %+v", got)
	}
}
