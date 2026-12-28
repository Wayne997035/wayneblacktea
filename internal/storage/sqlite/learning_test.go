package sqlite_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/learning"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/testutil/conformance"
	"github.com/google/uuid"
)

func openLearningStore(t *testing.T, dsn, workspaceID string) *sqlite.LearningStore {
	t.Helper()
	d, err := sqlite.OpenTemplated(t, context.Background(), dsn, workspaceID) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return sqlite.NewLearningStore(d)
}

func TestLearningStore_CreateConceptAndDueReviewRoundTrip(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openLearningStore(t, ":memory:", "")
	concept, err := s.CreateConcept(context.Background(), "FSRS", "spaced repetition", []string{"memory", "cards"})
	if err != nil {
		t.Fatalf("CreateConcept: %v", err)
	}
	if concept.Title != "FSRS" || len(concept.Tags) != 2 {
		t.Fatalf("unexpected concept: %+v", concept)
	}

	reviews, err := s.DueReviews(context.Background(), 10)
	if err != nil {
		t.Fatalf("DueReviews: %v", err)
	}
	if len(reviews) != 1 || reviews[0].ConceptID != concept.ID || reviews[0].ScheduleID == uuid.Nil {
		t.Fatalf("unexpected due reviews: %+v", reviews)
	}
}

// TestLearningStore_CountDueReviews_ActiveOnly pins that a concept taken out of
// the reviews is not counted as due: the number is the length of the list.
// [F1224-707]
func TestLearningStore_CountDueReviews_ActiveOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d, err := sqlite.OpenTemplated(t, ctx, ":memory:", "")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	s := sqlite.NewLearningStore(d)
	for _, status := range []string{"active", "mastered", "not_helpful"} {
		concept, err := s.CreateConcept(ctx, status, "content", nil)
		if err != nil {
			t.Fatalf("CreateConcept: %v", err)
		}
		if err := d.ExecContext(ctx, `UPDATE concepts SET status = ?1 WHERE id = ?2`, status, concept.ID.String()); err != nil {
			t.Fatalf("set status %s: %v", status, err)
		}
	}
	reviews, err := s.DueReviews(ctx, 10)
	if err != nil {
		t.Fatalf("DueReviews: %v", err)
	}
	count, err := s.CountDueReviews(ctx)
	if err != nil {
		t.Fatalf("CountDueReviews: %v", err)
	}
	if len(reviews) != 1 || count != 1 {
		t.Errorf("due reviews = %d, count = %d, want 1 and 1: only the active concept is due", len(reviews), count)
	}
}

// conformanceConcepts is an empty SQLite learning store for the shared checks.
func conformanceConcepts(t *testing.T) conformance.Concepts {
	t.Helper()
	ctx := context.Background()
	d, err := sqlite.OpenTemplated(t, ctx, ":memory:", "")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("preparing a concept: %v", err)
		}
	}
	text := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }
	return conformance.Concepts{
		Store: sqlite.NewLearningStore(d),
		Age: func(id uuid.UUID, created, due time.Time) {
			must(d.ExecContext(ctx, `UPDATE concepts SET created_at = ?1 WHERE id = ?2`, text(created), id.String()))
			must(d.ExecContext(ctx, `UPDATE review_schedule SET due_date = ?1 WHERE concept_id = ?2`, text(due), id.String()))
		},
		Reviewed: func(id uuid.UUID, count int, stability float64) {
			must(d.ExecContext(ctx, `UPDATE review_schedule SET review_count = ?1, stability = ?2 WHERE concept_id = ?3`,
				count, stability, id.String()))
		},
		Archive: func(id uuid.UUID) {
			must(d.ExecContext(ctx, `UPDATE concepts SET archived_at = ?1 WHERE id = ?2`, text(time.Now()), id.String()))
		},
	}
}

// [F1224-774]
func TestArchivedConceptsLeaveReviews_SQLite(t *testing.T) {
	t.Parallel()
	conformance.RunArchivedConceptsLeaveReviews(t, conformanceConcepts(t))
}

// [F1224-774]
func TestPruneKeepsConceptsInUse_SQLite(t *testing.T) {
	t.Parallel()
	conformance.RunPruneKeepsConceptsInUse(t, conformanceConcepts(t))
}

func TestLearningStore_NilTagsBecomeEmptySlice(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openLearningStore(t, ":memory:", "")
	concept, err := s.CreateConcept(context.Background(), "No tags", "content", nil)
	if err != nil {
		t.Fatalf("CreateConcept: %v", err)
	}
	if concept.Tags == nil || len(concept.Tags) != 0 {
		t.Fatalf("expected empty tags slice, got %#v", concept.Tags)
	}
}

func TestLearningStore_EmptyTable(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openLearningStore(t, ":memory:", "")
	reviews, err := s.DueReviews(context.Background(), 10)
	if err != nil {
		t.Fatalf("DueReviews: %v", err)
	}
	if len(reviews) != 0 {
		t.Fatalf("expected no due reviews, got %+v", reviews)
	}
	count, err := s.CountDueReviews(context.Background())
	if err != nil {
		t.Fatalf("CountDueReviews: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected count=0, got %d", count)
	}
}

// TestLearningStore_DueReviews_EmptyReturnsEmptyArrayNotNull is the
// mutation-provable regression test for the SQLite-only DueReviews nil-slice
// bug (learning.go:130-171 built `var out []learning.DueReview` and returned
// it unguarded, unlike the Postgres store's make([]DueReview, 0, len(rows))
// in internal/learning/store.go). json.Unmarshal([]byte("null"), &s) and
// json.Unmarshal([]byte("[]"), &s) both leave a zero-length slice, so
// len(reviews)==0 (as TestLearningStore_EmptyTable already asserts) cannot
// distinguish the two — this test marshals the store's return value directly
// and asserts the raw JSON text, which can.
func TestLearningStore_DueReviews_EmptyReturnsEmptyArrayNotNull(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openLearningStore(t, ":memory:", "")
	reviews, err := s.DueReviews(context.Background(), 10)
	if err != nil {
		t.Fatalf("DueReviews: %v", err)
	}
	raw, err := json.Marshal(reviews)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if got := strings.TrimSpace(string(raw)); got != "[]" {
		t.Errorf("raw JSON = %q, want exactly %q (nil slice must not serialize to JSON null)", got, "[]")
	}
}

func TestLearningStore_DueReviewPastVsFuture(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openLearningStore(t, ":memory:", "")
	if _, err := s.CreateConcept(context.Background(), "past", "due now", nil); err != nil {
		t.Fatalf("CreateConcept past: %v", err)
	}
	futureConcept, err := s.CreateConcept(context.Background(), "future", "review later", nil)
	if err != nil {
		t.Fatalf("CreateConcept future: %v", err)
	}
	reviews, err := s.DueReviews(context.Background(), 10)
	if err != nil {
		t.Fatalf("DueReviews initial: %v", err)
	}
	futureReview := findDueReview(t, reviews, futureConcept.ID)
	if err := s.SubmitReview(context.Background(), futureReview.ScheduleID, learning.CardState{
		Stability: futureReview.Stability, Difficulty: futureReview.Difficulty, ReviewCount: futureReview.ReviewCount,
	}, learning.Good); err != nil {
		t.Fatalf("SubmitReview future: %v", err)
	}

	reviews, err = s.DueReviews(context.Background(), 10)
	if err != nil {
		t.Fatalf("DueReviews after submit: %v", err)
	}
	if len(reviews) != 1 || reviews[0].Title != "past" {
		t.Fatalf("expected only past review to remain due, got %+v", reviews)
	}
	if !reviews[0].DueDate.Before(time.Now().UTC().Add(time.Second)) {
		t.Fatalf("remaining review should be due now/past, got %s", reviews[0].DueDate)
	}
}

func TestLearningStore_SubmitReviewUpdatesCountAndNotFound(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openLearningStore(t, ":memory:", "")
	if _, err := s.CreateConcept(context.Background(), "submit", "content", nil); err != nil {
		t.Fatalf("CreateConcept: %v", err)
	}
	reviews, err := s.DueReviews(context.Background(), 10)
	if err != nil {
		t.Fatalf("DueReviews: %v", err)
	}
	r := reviews[0]
	if err := s.SubmitReview(context.Background(), r.ScheduleID, learning.CardState{
		Stability: r.Stability, Difficulty: r.Difficulty, ReviewCount: r.ReviewCount,
	}, learning.Easy); err != nil {
		t.Fatalf("SubmitReview: %v", err)
	}
	count, err := s.CountDueReviews(context.Background())
	if err != nil {
		t.Fatalf("CountDueReviews: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected no due reviews after submit, got %d", count)
	}
	if err := s.SubmitReview(context.Background(), uuid.New(), learning.CardState{}, learning.Good); !errors.Is(err, learning.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing schedule, got %v", err)
	}
}

// TestLearningStore_GetScheduleState_MatchesDBRow verifies GetScheduleState
// (Ω7 fix) reads back exactly what SubmitReview wrote — the SQLite sibling
// of TestStore_GetScheduleState_MatchesDBRow (Postgres).
func TestLearningStore_GetScheduleState_MatchesDBRow(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openLearningStore(t, ":memory:", "")
	if _, err := s.CreateConcept(context.Background(), "get schedule state", "content", nil); err != nil {
		t.Fatalf("CreateConcept: %v", err)
	}
	reviews, err := s.DueReviews(context.Background(), 10)
	if err != nil {
		t.Fatalf("DueReviews: %v", err)
	}
	scheduleID := reviews[0].ScheduleID

	state := learning.CardState{Stability: 1.0, Difficulty: 0.3, ReviewCount: 0}
	for range 3 {
		if err := s.SubmitReview(context.Background(), scheduleID, state, learning.Good); err != nil {
			t.Fatalf("SubmitReview: %v", err)
		}
		got, err := s.GetScheduleState(context.Background(), scheduleID)
		if err != nil {
			t.Fatalf("GetScheduleState: %v", err)
		}
		state = got
	}

	if state.ReviewCount != 3 {
		t.Errorf("ReviewCount after 3 reviews: got %d, want 3", state.ReviewCount)
	}
	if state.Stability <= 0 {
		t.Errorf("Stability: got %v, want > 0", state.Stability)
	}
}

// TestLearningStore_GetScheduleState_NotFound verifies ErrNotFound for an
// unknown schedule ID.
func TestLearningStore_GetScheduleState_NotFound(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openLearningStore(t, ":memory:", "")
	if _, err := s.GetScheduleState(context.Background(), uuid.New()); !errors.Is(err, learning.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestLearningStore_WorkspaceIsolation(t *testing.T) {
	t.Parallel() // [F0925-10]
	wsA, wsB := uuid.New().String(), uuid.New().String()
	dsn := "file:learning-" + uuid.New().String() + "?mode=memory&cache=shared"
	storeA := openLearningStore(t, dsn, wsA)
	storeB := openLearningStore(t, dsn, wsB)

	if _, err := storeA.CreateConcept(context.Background(), "Only A", "content", nil); err != nil {
		t.Fatalf("CreateConcept A: %v", err)
	}
	reviewsB, err := storeB.DueReviews(context.Background(), 10)
	if err != nil {
		t.Fatalf("DueReviews B: %v", err)
	}
	if len(reviewsB) != 0 {
		t.Fatalf("workspace B should not see A reviews: %+v", reviewsB)
	}
}

func TestLearningStore_ContextCanceled(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openLearningStore(t, ":memory:", "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.CreateConcept(ctx, "cancel", "content", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func findDueReview(t *testing.T, reviews []learning.DueReview, conceptID uuid.UUID) learning.DueReview {
	t.Helper()
	for _, r := range reviews {
		if r.ConceptID == conceptID {
			return r
		}
	}
	t.Fatalf("missing due review for concept %s in %+v", conceptID, reviews)
	return learning.DueReview{}
}

// [F1224-402] The streak counts Taipei days. Noon today and 00:30 yesterday in
// Taipei are two days in a row there, but not in UTC, where 00:30 is the day before.
func TestLearningStore_LearningStats_StreakCountsTaipeiDays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d, err := sqlite.OpenTemplated(t, ctx, ":memory:", "")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	s := sqlite.NewLearningStore(d)
	midnight := learning.ReviewDay(time.Now()).Add(-8 * time.Hour) // 00:00 in Taipei
	for title, at := range map[string]time.Time{
		"noon today":      midnight.Add(12 * time.Hour),
		"early yesterday": midnight.Add(-24*time.Hour + 30*time.Minute),
	} {
		c, err := s.CreateConcept(ctx, title, "content", nil)
		if err != nil {
			t.Fatalf("CreateConcept: %v", err)
		}
		if err := d.ExecContext(ctx,
			`UPDATE review_schedule SET review_count = 1, last_review_at = ?1 WHERE concept_id = ?2`,
			at.Format("2006-01-02T15:04:05.000Z"), c.ID.String()); err != nil {
			t.Fatalf("set review time: %v", err)
		}
	}
	stats, err := s.LearningStats(ctx)
	if err != nil {
		t.Fatalf("LearningStats: %v", err)
	}
	if stats.StreakDays != 2 {
		t.Fatalf("StreakDays = %d, want 2", stats.StreakDays)
	}
}
