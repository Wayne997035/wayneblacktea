package conformance

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/learning"
	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
)

// conceptStore is what both backends' learning stores offer for these checks.
type conceptStore interface {
	CreateConcept(ctx context.Context, title, content string, tags []string) (*db.Concept, error)
	DueReviews(ctx context.Context, limit int) ([]learning.DueReview, error)
	CountDueReviews(ctx context.Context) (int, error)
	SubmitReview(ctx context.Context, scheduleID uuid.UUID, state learning.CardState, rating learning.Rating) error
	ListForAIReview(ctx context.Context, minReviewCount int) ([]learning.ConceptForReview, error)
	ReviewHistory(ctx context.Context) ([]learning.ConceptHistoryRow, error)
	LearningStats(ctx context.Context) (*learning.LearningStatsResult, error)
	SoftPruneDecayed(ctx context.Context, cutoff time.Time, strengthThreshold float64) (int64, error)
}

// Concepts is an empty learning store and the raw writes a test needs to put a
// concept in the past. Every function addresses the row by its concept id.
type Concepts struct {
	Store conceptStore
	// Age sets when the concept was created and when its review is due.
	Age func(id uuid.UUID, created, due time.Time)
	// Reviewed sets the review count and stability of the concept's schedule.
	Reviewed func(id uuid.UUID, count int, stability float64)
	// Archive marks the concept archived now.
	Archive func(id uuid.UUID)
}

func (c Concepts) create(t *testing.T, title string) uuid.UUID {
	t.Helper()
	concept, err := c.Store.CreateConcept(context.Background(), title, "content", nil)
	if err != nil {
		t.Fatalf("CreateConcept(%q): %v", title, err)
	}
	return concept.ID
}

func (c Concepts) historyTitles(t *testing.T) []string {
	t.Helper()
	rows, err := c.Store.ReviewHistory(context.Background())
	if err != nil {
		t.Fatalf("ReviewHistory: %v", err)
	}
	titles := make([]string, 0, len(rows))
	for _, row := range rows {
		titles = append(titles, row.Title)
	}
	slices.Sort(titles)
	return titles
}

// RunArchivedConceptsLeaveReviews checks that an archived concept is in none of
// the places a review starts from: the due list, its count, the list sent to the
// model, the history and the number of mastered concepts. Reviews already done
// still count, they happened. [F1224-774]
func RunArchivedConceptsLeaveReviews(t *testing.T, c Concepts) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	kept, archived := c.create(t, "kept"), c.create(t, "archived")
	for _, id := range []uuid.UUID{kept, archived} {
		c.Age(id, now.Add(-200*24*time.Hour), now.Add(-time.Hour))
		c.Reviewed(id, 20, 5) // 20 reviews and 45 days between them: mastered
	}
	c.Archive(archived)

	due, err := c.Store.DueReviews(ctx, 10)
	if err != nil {
		t.Fatalf("DueReviews: %v", err)
	}
	if len(due) != 1 || due[0].ConceptID != kept {
		t.Errorf("DueReviews = %+v, want only the concept that is not archived", due)
	}
	if n, err := c.Store.CountDueReviews(ctx); err != nil || n != 1 {
		t.Errorf("CountDueReviews = %d, %v, want 1", n, err)
	}
	forModel, err := c.Store.ListForAIReview(ctx, 5)
	if err != nil {
		t.Fatalf("ListForAIReview: %v", err)
	}
	if len(forModel) != 1 || forModel[0].ID != kept {
		t.Errorf("ListForAIReview = %+v, want only the concept that is not archived", forModel)
	}
	if got := c.historyTitles(t); !slices.Equal(got, []string{"kept"}) {
		t.Errorf("ReviewHistory = %v, want [kept]", got)
	}
	stats, err := c.Store.LearningStats(ctx)
	if err != nil {
		t.Fatalf("LearningStats: %v", err)
	}
	if stats.TotalConcepts != 1 || stats.Mastered != 1 || stats.TotalReviews != 40 {
		t.Errorf("LearningStats = %+v, want 1 concept, 1 mastered and 40 reviews", *stats)
	}
}

// RunPruneKeepsConceptsInUse checks which old concepts the daily job archives:
// only those whose review has been due, and left, since before the cutoff.
// [F1224-774]
func RunPruneKeepsConceptsInUse(t *testing.T, c Concepts) {
	t.Helper()
	ctx := context.Background()
	const day = 24 * time.Hour
	now := time.Now().UTC()
	cutoff := now.Add(-90 * day)

	for title, age := range map[string]struct{ created, due time.Duration }{
		"due in half a year": {-400 * day, 180 * day},
		"due last week":      {-400 * day, -7 * day},
		"left for 89 days":   {-400 * day, -89 * day},
		"left for 91 days":   {-400 * day, -91 * day},
		"new and left":       {-10 * day, -10 * day},
	} {
		c.Age(c.create(t, title), now.Add(age.created), now.Add(age.due))
	}
	// Reviewed today after being left for a year.
	back := c.create(t, "reviewed today")
	c.Age(back, now.Add(-400*day), now.Add(-365*day))
	due, err := c.Store.DueReviews(ctx, 10)
	if err != nil {
		t.Fatalf("DueReviews: %v", err)
	}
	i := slices.IndexFunc(due, func(r learning.DueReview) bool { return r.ConceptID == back })
	if i < 0 {
		t.Fatalf("DueReviews = %+v, want the concept left for a year in it", due)
	}
	if err := c.Store.SubmitReview(ctx, due[i].ScheduleID, learning.CardState{Stability: 1, Difficulty: 0.3}, learning.Good); err != nil {
		t.Fatalf("SubmitReview: %v", err)
	}

	n, err := c.Store.SoftPruneDecayed(ctx, cutoff, 0.05)
	if err != nil {
		t.Fatalf("SoftPruneDecayed: %v", err)
	}
	if n != 1 {
		t.Errorf("SoftPruneDecayed = %d, want 1", n)
	}
	want := []string{"due in half a year", "due last week", "left for 89 days", "new and left", "reviewed today"}
	if got := c.historyTitles(t); !slices.Equal(got, want) {
		t.Errorf("concepts left = %v, want %v", got, want)
	}
}
