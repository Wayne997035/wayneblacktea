package trace_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/trace"
	"github.com/google/uuid"
)

// fakeKey is assembled at run time so no literal key sits in the source.
func fakeKey() string { return "sk-" + strings.Repeat("a", 24) }

func openSQLiteTraceStore(t *testing.T) *sqlite.TraceStore {
	t.Helper()
	d, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "trace.db"), "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return sqlite.NewTraceStore(d)
}

func newSpan(runID uuid.UUID, seq int) trace.Span {
	// Sub-millisecond digits prove both stores truncate the same way.
	at := time.Date(2026, 12, 1, 10, 0, seq, 123456789, time.UTC)
	return trace.Span{
		ID: uuid.New(), RunID: runID, Type: trace.SpanModelCall, Sequence: seq,
		StartedAt: at, FinishedAt: at.Add(time.Second),
	}
}

// metaStrings lists every text value of a span that Prepare covers.
func metaStrings(s trace.Span) []string {
	m := s.Metadata
	return []string{
		s.Summary, m.Status, m.TriggerType, m.TriggerRef, m.PrincipalKind,
		m.Provider, m.Model, m.FinishReason, m.ErrorCode,
	}
}

// insertAndList writes spans without calling Prepare first and reads them back.
func insertAndList(t *testing.T, store *sqlite.TraceStore, runID uuid.UUID, spans []trace.Span) []trace.Span {
	t.Helper()
	ctx := context.Background()
	if err := store.InsertSpans(ctx, spans); err != nil {
		t.Fatalf("InsertSpans: %v", err)
	}
	got, err := store.ListByRunID(ctx, runID)
	if err != nil {
		t.Fatalf("ListByRunID: %v", err)
	}
	if len(got) != len(spans) {
		t.Fatalf("read %d spans, want %d", len(got), len(spans))
	}
	return got
}

// [F1223-40] A credential crossing the clip point is redacted before the clip,
// and NUL / invalid UTF-8 never reach the database.
func TestTraceStore_PrepareBeforeClip(t *testing.T) {
	runID := uuid.New()
	straddle := newSpan(runID, 0)
	straddle.Summary = strings.Repeat("x", 190) + fakeKey()
	straddle.Metadata.TriggerRef = strings.Repeat("x", 190) + fakeKey()
	dirty := newSpan(runID, 1)
	dirty.Summary = "a\x00b\xffc"
	dirty.Metadata.Model = "m\x00\xfe"
	long := newSpan(runID, 2)
	long.Summary = strings.Repeat("界", 500)

	got := insertAndList(t, openSQLiteTraceStore(t), runID, []trace.Span{straddle, dirty, long})

	for _, s := range got {
		for _, v := range metaStrings(s) {
			if strings.Contains(v, "sk-a") {
				t.Errorf("span %d keeps a key fragment: %q", s.Sequence, v)
			}
			if n := utf8.RuneCountInString(v); n > 201 {
				t.Errorf("span %d field has %d runes, want at most 201", s.Sequence, n)
			}
			if strings.ContainsRune(v, 0) || !utf8.ValidString(v) {
				t.Errorf("span %d field is not clean text: %q", s.Sequence, v)
			}
		}
	}
	if got[1].Summary != "abc" || got[1].Metadata.Model != "m" {
		t.Errorf("cleaned values = %q / %q, want abc / m", got[1].Summary, got[1].Metadata.Model)
	}
}

// [F1223-40] [F1223-46] No marker of the registry reaches the database as
// written, in the summary or in any metadata string.
func TestTraceStore_NeutralizesEveryMarker(t *testing.T) {
	store := openSQLiteTraceStore(t)
	markers := safetext.BoundaryMarkers()
	if len(markers) == 0 {
		t.Fatal("no boundary markers to test")
	}
	for i, marker := range markers {
		runID := uuid.New()
		s := newSpan(runID, i)
		s.Summary = "ref=" + marker
		s.Metadata = trace.Metadata{
			Status: marker, TriggerType: marker, TriggerRef: marker, PrincipalKind: marker,
			Provider: marker, Model: marker, FinishReason: marker, ErrorCode: marker,
		}
		got := insertAndList(t, store, runID, []trace.Span{s})
		for f, v := range metaStrings(got[0]) {
			if strings.Contains(v, marker) {
				t.Errorf("marker %d survived in field %d: %q", i, f, v)
			}
		}
	}
}

// [F1223-40] Prepare hands back a copy; the caller's spans are not rewritten.
func TestPrepare_ReturnsCopy(t *testing.T) {
	in := []trace.Span{{Summary: fakeKey(), Metadata: trace.Metadata{Model: fakeKey()}}}
	orig := slices.Clone(in)
	out := trace.Prepare(in)
	if in[0] != orig[0] {
		t.Errorf("input was modified: %+v", in[0])
	}
	if strings.Contains(out[0].Summary, fakeKey()) || strings.Contains(out[0].Metadata.Model, fakeKey()) {
		t.Errorf("copy is not redacted: %+v", out[0])
	}
}

// [F1223-40] [F1223-46]
func TestDigestText(t *testing.T) {
	sum := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return "sha256:" + hex.EncodeToString(h[:])
	}
	cases := []struct{ name, in, want string }{
		{"empty stays empty", "", ""},
		{"plain text", "hello", sum("hello")},
		{"credential is redacted before hashing", "k " + fakeKey(), sum("k [REDACTED:openai-key]")},
		{"NUL and bad UTF-8 are dropped before hashing", "a\x00b\xff", sum("ab")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := trace.DigestText(tc.in); got != tc.want {
				t.Errorf("DigestText = %q, want %q", got, tc.want)
			}
		})
	}
}
