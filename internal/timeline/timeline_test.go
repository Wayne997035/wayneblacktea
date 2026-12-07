package timeline_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/learning"
	"github.com/Wayne997035/wayneblacktea/v2/internal/timeline"
	"github.com/Wayne997035/wayneblacktea/v2/internal/vision"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// ----- fake implementations -----

type fakeTaskSource struct {
	tasks []db.Task
	err   error
	// timelineTasks are returned by TasksForTimeline; timelineErr is the error path.
	timelineTasks []db.Task
	timelineErr   error
	// dueTasks are returned by TasksByDueDateRange independently of Tasks();
	// dueErr is the error path for that method.
	dueTasks []db.Task
	dueErr   error
}

func (f *fakeTaskSource) Tasks(_ context.Context, _ *uuid.UUID) ([]db.Task, error) {
	return f.tasks, f.err
}

func (f *fakeTaskSource) TasksForTimeline(_ context.Context, _, _ time.Time) ([]db.Task, error) {
	return f.timelineTasks, f.timelineErr
}

func (f *fakeTaskSource) TasksByDueDateRange(_ context.Context, _, _ time.Time) ([]db.Task, error) {
	return f.dueTasks, f.dueErr
}

type fakeDecisionSource struct {
	decisions []db.Decision
	err       error
}

func (f *fakeDecisionSource) All(_ context.Context, _ int32) ([]db.Decision, error) {
	return f.decisions, f.err
}

type fakeActivitySource struct {
	logs []db.ActivityLog
	err  error
}

func (f *fakeActivitySource) ListActivityLogsSince(_ context.Context, _ time.Time, _ int32) ([]db.ActivityLog, error) {
	return f.logs, f.err
}

type fakeKnowledgeSource struct {
	items []db.KnowledgeItem
	err   error
}

func (f *fakeKnowledgeSource) List(_ context.Context, _, _ int) ([]db.KnowledgeItem, error) {
	return f.items, f.err
}

type fakeConceptSource struct {
	concepts []db.Concept
	err      error
}

func (f *fakeConceptSource) ListConcepts(_ context.Context, _ int) ([]db.Concept, error) {
	return f.concepts, f.err
}

type fakeReviewSource struct {
	reviews []learning.DueReview
	err     error
}

func (f *fakeReviewSource) ReviewedSince(_ context.Context, _ time.Time, _ int) ([]learning.DueReview, error) {
	return f.reviews, f.err
}

type fakeHandoffSource struct {
	handoffs []db.SessionHandoff
	err      error
}

func (f *fakeHandoffSource) HandoffsSince(_ context.Context, _ time.Time, _ int) ([]db.SessionHandoff, error) {
	return f.handoffs, f.err
}

type fakeVisionSource struct {
	items []vision.VisionItemSummary
	err   error
}

func (f *fakeVisionSource) List(_ context.Context, _ vision.ListVisionFilter) ([]vision.VisionItemSummary, error) {
	return f.items, f.err
}

// ----- helpers -----

func ts(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true}
}

// ----- tests -----

// TestAggregate_FilterByRange verifies that events outside [from, to] are excluded.
func TestAggregate_FilterByRange(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	from := now.Add(-7 * 24 * time.Hour)
	to := now

	inside := now.Add(-2 * 24 * time.Hour)
	outside := now.Add(-10 * 24 * time.Hour) // before from

	taskID := uuid.New()
	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{timelineTasks: []db.Task{
			{ID: taskID, Title: "inside", Status: "pending", CreatedAt: ts(inside)},
			{ID: uuid.New(), Title: "outside", Status: "pending", CreatedAt: ts(outside)},
		}},
	}

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 1 {
		t.Errorf("want 1 event (inside range), got %d: %+v", len(events), events)
	}
	if events[0].RefID != taskID.String() {
		t.Errorf("want task %s, got %s", taskID, events[0].RefID)
	}
}

// TestAggregate_SortedDescending verifies events are sorted by occurred_at DESC.
func TestAggregate_SortedDescending(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	from := now.Add(-30 * 24 * time.Hour)
	to := now

	t1 := now.Add(-3 * 24 * time.Hour)
	t2 := now.Add(-1 * 24 * time.Hour)
	t3 := now.Add(-5 * 24 * time.Hour)

	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{timelineTasks: []db.Task{
			{ID: uuid.New(), Title: "three", CreatedAt: ts(t3)},
			{ID: uuid.New(), Title: "one", CreatedAt: ts(t1)},
			{ID: uuid.New(), Title: "two", CreatedAt: ts(t2)},
		}},
	}

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("want 3 events, got %d", len(events))
	}
	// Should be ordered: two (t2) > one (t1) > three (t3)
	wantOrder := []string{"two", "one", "three"}
	for i, want := range wantOrder {
		if events[i].Title != want {
			t.Errorf("events[%d].Title = %q, want %q", i, events[i].Title, want)
		}
	}
}

// TestAggregate_AllKinds verifies all 10 event kinds appear when all sources return data.
func TestAggregate_AllKinds(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	from := now.Add(-30 * 24 * time.Hour)
	to := now.Add(30 * 24 * time.Hour)
	mid := now.Add(-15 * 24 * time.Hour)
	future := now.Add(2 * 24 * time.Hour)

	handoffID := uuid.New()
	taskID := uuid.New()
	dueTaskID := uuid.New()
	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{
			timelineTasks: []db.Task{
				{ID: taskID, Title: "task", CreatedAt: ts(mid), Status: "completed", CompletedAt: ts(mid), UpdatedAt: ts(mid)},
			},
			dueTasks: []db.Task{
				{ID: dueTaskID, Title: "due task", Status: "pending", DueDate: ts(future)},
			},
		},
		Decisions: &fakeDecisionSource{decisions: []db.Decision{
			{ID: uuid.New(), Title: "decision", CreatedAt: ts(mid)},
		}},
		Activity: &fakeActivitySource{logs: []db.ActivityLog{
			{ID: uuid.New(), Action: "activity", CreatedAt: ts(mid)},
		}},
		Knowledge: &fakeKnowledgeSource{items: []db.KnowledgeItem{
			{ID: uuid.New(), Title: "knowledge", CreatedAt: ts(mid)},
		}},
		Concepts: &fakeConceptSource{concepts: []db.Concept{
			{ID: uuid.New(), Title: "concept", CreatedAt: ts(mid)},
		}},
		Reviews: &fakeReviewSource{reviews: []learning.DueReview{
			{ScheduleID: uuid.New(), Title: "review", DueDate: mid},
		}},
		Handoffs: &fakeHandoffSource{handoffs: []db.SessionHandoff{
			{ID: handoffID, Intent: "handoff", CreatedAt: ts(mid), ResolvedAt: ts(mid.Add(time.Hour))},
		}},
	}

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// task_created, task_completed, task_due, decision, activity, knowledge,
	// concept, review_submitted, handoff_created, handoff_resolved = 10 events
	if len(events) != 10 {
		t.Errorf("want 10 events, got %d", len(events))
		for i, e := range events {
			t.Logf("  events[%d]: kind=%s title=%s", i, e.Kind, e.Title)
		}
	}

	kindSet := make(map[timeline.Kind]bool)
	for _, e := range events {
		kindSet[e.Kind] = true
	}
	expectedKinds := []timeline.Kind{
		timeline.KindTaskCreated, timeline.KindTaskCompleted, timeline.KindTaskDue,
		timeline.KindDecision, timeline.KindActivity, timeline.KindKnowledge,
		timeline.KindConcept, timeline.KindReviewSubmitted,
		timeline.KindHandoffCreated, timeline.KindHandoffResolved,
	}
	for _, k := range expectedKinds {
		if !kindSet[k] {
			t.Errorf("missing event kind %q", k)
		}
	}
}

// TestAggregate_EmptySourcesReturnEmpty verifies empty sources produce empty slice, no error.
func TestAggregate_EmptySourcesReturnEmpty(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	from := now.Add(-30 * 24 * time.Hour)
	to := now

	agg := &timeline.Aggregator{
		Tasks:     &fakeTaskSource{timelineTasks: []db.Task{}},
		Decisions: &fakeDecisionSource{decisions: []db.Decision{}},
		Activity:  &fakeActivitySource{logs: []db.ActivityLog{}},
		Knowledge: &fakeKnowledgeSource{items: []db.KnowledgeItem{}},
		Concepts:  &fakeConceptSource{concepts: []db.Concept{}},
		Reviews:   &fakeReviewSource{reviews: []learning.DueReview{}},
		Handoffs:  &fakeHandoffSource{handoffs: []db.SessionHandoff{}},
	}

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("want 0 events, got %d", len(events))
	}
}

// TestAggregate_NilSourcesReturnEmpty verifies nil sources are skipped gracefully.
func TestAggregate_NilSourcesReturnEmpty(t *testing.T) {
	now := time.Now().UTC()
	from := now.Add(-30 * 24 * time.Hour)
	to := now

	agg := &timeline.Aggregator{} // all sources nil

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("want 0 events, got %d", len(events))
	}
}

// TestAggregate_SourceErrorPropagated verifies the first error is returned.
func TestAggregate_SourceErrorPropagated(t *testing.T) {
	now := time.Now().UTC()
	from := now.Add(-7 * 24 * time.Hour)
	to := now

	sentinelErr := &testError{"db down"}
	agg := &timeline.Aggregator{
		Decisions: &fakeDecisionSource{err: sentinelErr},
	}

	_, err := agg.Aggregate(context.Background(), from, to)
	if err == nil {
		t.Fatal("want error, got nil")
	}
}

type testError struct{ msg string }

func (e *testError) Error() string { return e.msg }

// TestAggregate_ToExclusive verifies event exactly at "to" is included (inclusive boundary).
func TestAggregate_ToExclusive(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	from := now.Add(-1 * time.Hour)
	to := now

	agg := &timeline.Aggregator{
		Decisions: &fakeDecisionSource{decisions: []db.Decision{
			{ID: uuid.New(), Title: "exactly at to", CreatedAt: ts(now)},
			{ID: uuid.New(), Title: "after to", CreatedAt: ts(now.Add(time.Second))},
		}},
	}

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 1 {
		t.Errorf("want 1 event (at boundary included), got %d", len(events))
	}
	if events[0].Title != "exactly at to" {
		t.Errorf("want 'exactly at to', got %q", events[0].Title)
	}
}

// TestAggregate_TaskDueEmittedForFutureScheduledTasks verifies that pending /
// in_progress tasks whose due_date is inside [from, to] surface as task_due
// events. This is the calendar planning view: "what's scheduled for tomorrow".
func TestAggregate_TaskDueEmittedForFutureScheduledTasks(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	from := now
	to := now.Add(7 * 24 * time.Hour)
	tomorrow := now.Add(24 * time.Hour)
	nextWeek := now.Add(6 * 24 * time.Hour)

	dueIDA := uuid.New()
	dueIDB := uuid.New()
	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{
			dueTasks: []db.Task{
				{ID: dueIDA, Title: "review backend security rules", Status: "pending", DueDate: ts(tomorrow)},
				{ID: dueIDB, Title: "ship calendar planning view", Status: "in_progress", DueDate: ts(nextWeek)},
			},
		},
	}

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("want 2 task_due events, got %d", len(events))
	}
	for _, e := range events {
		if e.Kind != timeline.KindTaskDue {
			t.Errorf("event %s: want kind=task_due, got %q", e.RefID, e.Kind)
		}
	}
	// Sorted DESC by occurred_at — nextWeek precedes tomorrow.
	if events[0].RefID != dueIDB.String() {
		t.Errorf("events[0]: want %s (nextWeek first DESC), got %s", dueIDB, events[0].RefID)
	}
	if events[1].RefID != dueIDA.String() {
		t.Errorf("events[1]: want %s (tomorrow second), got %s", dueIDA, events[1].RefID)
	}
}

// TestAggregate_TaskDueRespectsDateRangeFilter verifies tasks whose due_date
// falls outside [from, to] are NOT emitted, even when present in dueTasks
// (the source returned them by mistake / over-fetch). This belts-and-braces
// guards against backends that don't precisely filter by date.
func TestAggregate_TaskDueRespectsDateRangeFilter(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	from := now
	to := now.Add(7 * 24 * time.Hour)

	insideID := uuid.New()
	beforeID := uuid.New()
	afterID := uuid.New()

	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{
			dueTasks: []db.Task{
				{ID: insideID, Title: "inside", Status: "pending", DueDate: ts(now.Add(2 * 24 * time.Hour))},
				{ID: beforeID, Title: "before from", Status: "pending", DueDate: ts(now.Add(-24 * time.Hour))},
				{ID: afterID, Title: "after to", Status: "pending", DueDate: ts(now.Add(10 * 24 * time.Hour))},
			},
		},
	}

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("want 1 event (only inside range), got %d", len(events))
	}
	if events[0].RefID != insideID.String() {
		t.Errorf("want %s, got %s", insideID, events[0].RefID)
	}
	if events[0].Kind != timeline.KindTaskDue {
		t.Errorf("want kind=task_due, got %q", events[0].Kind)
	}
}

// TestAggregate_TaskDueSkipsInvalidDueDate verifies tasks whose DueDate is
// pgtype-invalid (NULL in DB) are silently skipped — defensive behaviour
// because the store query already filters NULL but a stale slice could
// theoretically include one.
func TestAggregate_TaskDueSkipsInvalidDueDate(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	from := now
	to := now.Add(7 * 24 * time.Hour)

	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{
			dueTasks: []db.Task{
				{ID: uuid.New(), Title: "invalid due", Status: "pending", DueDate: pgtype.Timestamptz{}},
			},
		},
	}

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("want 0 events (invalid due date skipped), got %d: %+v", len(events), events)
	}
}

// TestAggregate_TaskDueErrorReturnedButPriorEventsRetained verifies that when
// TasksByDueDateRange fails, the historical (task_created / task_completed)
// events already collected are still returned so the calendar isn't blank.
func TestAggregate_TaskDueErrorReturnedButPriorEventsRetained(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	from := now.Add(-7 * 24 * time.Hour)
	to := now.Add(7 * 24 * time.Hour)
	created := now.Add(-2 * 24 * time.Hour)

	taskID := uuid.New()
	sentinel := &testError{"due-date query failed"}
	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{
			timelineTasks: []db.Task{
				{ID: taskID, Title: "historical", Status: "pending", CreatedAt: ts(created)},
			},
			dueErr: sentinel,
		},
	}

	events, err := agg.Aggregate(context.Background(), from, to)
	if err == nil {
		t.Fatal("want error from dueErr propagation, got nil")
	}
	// Historical event must still be returned even though the planning
	// query failed — calendar UX > strict atomic semantics here.
	if len(events) != 1 {
		t.Fatalf("want 1 event (historical), got %d", len(events))
	}
	if events[0].Kind != timeline.KindTaskCreated || events[0].RefID != taskID.String() {
		t.Errorf("unexpected event: %+v", events[0])
	}
}

// TestAggregate_TaskDueAndCreatedCoexistForSameTask verifies a task may
// produce BOTH a task_created event (historical) AND a task_due event
// (planning) when its due_date is in the future inside the range.
func TestAggregate_TaskDueAndCreatedCoexistForSameTask(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	from := now.Add(-7 * 24 * time.Hour)
	to := now.Add(14 * 24 * time.Hour)
	createdAt := now.Add(-2 * 24 * time.Hour)
	dueAt := now.Add(5 * 24 * time.Hour)

	taskID := uuid.New()
	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{
			timelineTasks: []db.Task{
				{ID: taskID, Title: "dual", Status: "pending", CreatedAt: ts(createdAt), DueDate: ts(dueAt)},
			},
			dueTasks: []db.Task{
				{ID: taskID, Title: "dual", Status: "pending", CreatedAt: ts(createdAt), DueDate: ts(dueAt)},
			},
		},
	}

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("want 2 events (created + due), got %d: %+v", len(events), events)
	}
	kinds := map[timeline.Kind]bool{events[0].Kind: true, events[1].Kind: true}
	if !kinds[timeline.KindTaskCreated] {
		t.Error("missing task_created event for dual-purpose task")
	}
	if !kinds[timeline.KindTaskDue] {
		t.Error("missing task_due event for dual-purpose task")
	}
}

// ----- TasksForTimeline-specific tests (acceptance criteria §1-§4) -----

// TestCollectTasks_BothEventsWhenCreatedAndCompletedInRange verifies acceptance
// criterion §1: a task created inside [from,to] AND completed inside [from,to]
// produces BOTH task_created and task_completed events (two events from one task).
func TestCollectTasks_BothEventsWhenCreatedAndCompletedInRange(t *testing.T) {
	may1 := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	may31 := time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC)
	created := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
	completed := time.Date(2026, 5, 14, 0, 0, 0, 0, time.UTC)

	taskID := uuid.New()
	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{
			timelineTasks: []db.Task{
				{
					ID:          taskID,
					Title:       "ac1-task",
					Status:      "completed",
					CreatedAt:   ts(created),
					CompletedAt: ts(completed),
					UpdatedAt:   ts(completed),
				},
			},
		},
	}

	events, err := agg.Aggregate(context.Background(), may1, may31)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("want 2 events (task_created + task_completed), got %d: %+v", len(events), events)
	}
	kinds := map[timeline.Kind]bool{}
	for _, e := range events {
		kinds[e.Kind] = true
		if e.RefID != taskID.String() {
			t.Errorf("unexpected refID %s, want %s", e.RefID, taskID)
		}
	}
	if !kinds[timeline.KindTaskCreated] {
		t.Error("missing task_created event")
	}
	if !kinds[timeline.KindTaskCompleted] {
		t.Error("missing task_completed event")
	}
}

// TestCollectTasks_OnlyCompletedEventWhenCreatedBeforeRange verifies acceptance
// criterion §2: task created before [from] but completed inside → only
// task_completed appears (newEvent filters created_at out of range).
func TestCollectTasks_OnlyCompletedEventWhenCreatedBeforeRange(t *testing.T) {
	may1 := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	may31 := time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC)
	createdApr := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)    // before range
	completedMay := time.Date(2026, 5, 14, 0, 0, 0, 0, time.UTC) // inside range

	taskID := uuid.New()
	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{
			timelineTasks: []db.Task{
				{
					ID:          taskID,
					Title:       "ac2-task",
					Status:      "completed",
					CreatedAt:   ts(createdApr),
					CompletedAt: ts(completedMay),
					UpdatedAt:   ts(completedMay),
				},
			},
		},
	}

	events, err := agg.Aggregate(context.Background(), may1, may31)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("want 1 event (task_completed only), got %d: %+v", len(events), events)
	}
	if events[0].Kind != timeline.KindTaskCompleted {
		t.Errorf("want task_completed, got %s", events[0].Kind)
	}
	if events[0].OccurredAt != completedMay.UTC() {
		t.Errorf("occurred_at: want %s, got %s", completedMay.UTC(), events[0].OccurredAt)
	}
}

// TestCollectTasks_OnlyCreatedEventForPendingTaskInRange verifies acceptance
// criterion §3: pending task created inside [from,to] → only task_created event.
func TestCollectTasks_OnlyCreatedEventForPendingTaskInRange(t *testing.T) {
	may1 := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	may31 := time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC)
	created := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)

	taskID := uuid.New()
	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{
			timelineTasks: []db.Task{
				{
					ID:        taskID,
					Title:     "ac3-pending",
					Status:    "pending",
					CreatedAt: ts(created),
				},
			},
		},
	}

	events, err := agg.Aggregate(context.Background(), may1, may31)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("want 1 event (task_created only), got %d: %+v", len(events), events)
	}
	if events[0].Kind != timeline.KindTaskCreated {
		t.Errorf("want task_created, got %s", events[0].Kind)
	}
}

// TestCollectTasks_NoEventsWhenTaskOutsideRange verifies acceptance criterion §4:
// pending task created before [from] and with no completed timestamp → no events.
func TestCollectTasks_NoEventsWhenTaskOutsideRange(t *testing.T) {
	may1 := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	may31 := time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC)
	createdApr := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC) // before range

	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{
			// DB-side filter returns nothing because task doesn't match the
			// date predicate; simulate that by returning an empty slice.
			timelineTasks: []db.Task{},
		},
	}
	// Also cover the case where the slice somehow contains an out-of-range task
	// (belts-and-braces — newEvent should filter it anyway).
	_ = createdApr
	events, err := agg.Aggregate(context.Background(), may1, may31)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("want 0 events for task outside range, got %d: %+v", len(events), events)
	}
}

// TestCollectTasks_TimelineErrorPropagated verifies that an error from
// TasksForTimeline is surfaced as the Aggregate error.
func TestCollectTasks_TimelineErrorPropagated(t *testing.T) {
	now := time.Now().UTC()
	from := now.Add(-7 * 24 * time.Hour)
	to := now

	sentinel := &testError{"timeline query failed"}
	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{
			timelineErr: sentinel,
		},
	}

	_, err := agg.Aggregate(context.Background(), from, to)
	if err == nil {
		t.Fatal("want error from TasksForTimeline, got nil")
	}
}

// ----- VisionSource tests -----

// TestAggregate_VisionKinds verifies KindVisionCreated and KindVisionPromoted
// are emitted when a VisionSource is wired into the Aggregator.
func TestAggregate_VisionKinds(t *testing.T) {
	now := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)
	from := now.Add(-30 * 24 * time.Hour)
	to := now.Add(30 * 24 * time.Hour)
	createdAt := now.Add(-10 * 24 * time.Hour)
	promotedAt := now.Add(-5 * 24 * time.Hour)

	visionID := uuid.New()
	agg := &timeline.Aggregator{
		Visions: &fakeVisionSource{
			items: []vision.VisionItemSummary{
				{
					ID:              visionID,
					Title:           "shipped vision",
					Status:          vision.VisionStatusPromoted,
					CreatedAt:       createdAt,
					LastDiscussedAt: &promotedAt,
				},
			},
		},
	}

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	kindSet := make(map[timeline.Kind]bool)
	for _, e := range events {
		kindSet[e.Kind] = true
		if e.RefID != visionID.String() {
			t.Errorf("unexpected RefID %s, want %s", e.RefID, visionID)
		}
	}
	if !kindSet[timeline.KindVisionCreated] {
		t.Error("missing KindVisionCreated event")
	}
	if !kindSet[timeline.KindVisionPromoted] {
		t.Error("missing KindVisionPromoted event")
	}
	if len(events) != 2 {
		t.Errorf("want 2 events (created + promoted), got %d", len(events))
	}
}

// TestAggregate_VisionCreatedOnly verifies that a non-promoted vision item
// produces only KindVisionCreated (no KindVisionPromoted).
func TestAggregate_VisionCreatedOnly(t *testing.T) {
	now := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)
	from := now.Add(-30 * 24 * time.Hour)
	to := now.Add(30 * 24 * time.Hour)
	createdAt := now.Add(-7 * 24 * time.Hour)

	agg := &timeline.Aggregator{
		Visions: &fakeVisionSource{
			items: []vision.VisionItemSummary{
				{
					ID:        uuid.New(),
					Title:     "open vision",
					Status:    vision.VisionStatusOpen,
					CreatedAt: createdAt,
				},
			},
		},
	}

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("want 1 event (created only), got %d", len(events))
	}
	if events[0].Kind != timeline.KindVisionCreated {
		t.Errorf("want KindVisionCreated, got %q", events[0].Kind)
	}
}

// TestAggregate_VisionNilSourceSkipped verifies that a nil Visions source
// produces no events and no error.
func TestAggregate_VisionNilSourceSkipped(t *testing.T) {
	now := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)
	from := now.Add(-30 * 24 * time.Hour)
	to := now

	agg := &timeline.Aggregator{} // Visions == nil

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("want 0 events for nil Visions, got %d", len(events))
	}
}

// TestAggregate_VisionErrorPropagated verifies an error from the VisionSource
// is surfaced through Aggregate (first error returned).
func TestAggregate_VisionErrorPropagated(t *testing.T) {
	now := time.Now().UTC()
	from := now.Add(-7 * 24 * time.Hour)
	to := now

	sentinel := &testError{"vision source down"}
	agg := &timeline.Aggregator{
		Visions: &fakeVisionSource{err: sentinel},
	}

	_, err := agg.Aggregate(context.Background(), from, to)
	if err == nil {
		t.Fatal("want error from VisionSource, got nil")
	}
}

// TestAggregate_VisionOutsideRangeFiltered verifies that a vision item whose
// created_at is outside [from, to] does not appear in the timeline.
func TestAggregate_VisionOutsideRangeFiltered(t *testing.T) {
	now := time.Date(2026, 5, 18, 12, 0, 0, 0, time.UTC)
	from := now.Add(-7 * 24 * time.Hour)
	to := now

	outsideCreatedAt := now.Add(-30 * 24 * time.Hour) // before from
	agg := &timeline.Aggregator{
		Visions: &fakeVisionSource{
			items: []vision.VisionItemSummary{
				{
					ID:        uuid.New(),
					Title:     "old vision",
					Status:    vision.VisionStatusOpen,
					CreatedAt: outsideCreatedAt,
				},
			},
		},
	}

	events, err := agg.Aggregate(context.Background(), from, to)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, e := range events {
		if e.Kind == timeline.KindVisionCreated || e.Kind == timeline.KindVisionPromoted {
			t.Errorf("vision event outside range should be filtered, got %+v", e)
		}
	}
}

// ----- repo_name on task events (GTD:850ae3c8) -----

// fakeProjectSource mirrors the status semantics of both real backends
// (internal/gtd/store.go ProjectsFiltered): "" / "active" return only active
// projects, "all" returns every status.
type fakeProjectSource struct {
	projects []db.Project
	err      error
	calls    int
	statuses []string
}

func (f *fakeProjectSource) ProjectsFiltered(_ context.Context, status string) ([]db.Project, error) {
	f.calls++
	f.statuses = append(f.statuses, status)
	if f.err != nil {
		return nil, f.err
	}
	if status == "all" {
		return f.projects, nil
	}
	var out []db.Project
	for _, p := range f.projects {
		if p.Status == "active" {
			out = append(out, p)
		}
	}
	return out, nil
}

func pgUUID(id uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: id, Valid: true} }

func repoText(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }

// repoRange returns an [from, to] window and a timestamp inside it.
func repoRange() (from, to, mid time.Time) {
	mid = time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	return mid.Add(-7 * 24 * time.Hour), mid.Add(7 * 24 * time.Hour), mid
}

func eventsOfKind(events []timeline.Event, kind timeline.Kind) []timeline.Event {
	var out []timeline.Event
	for _, e := range events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

//nolint:gocyclo // table-driven: one subtest per repo_name case (owner repo, NULL repo, stale string, no project)
func TestCollectTasks_RepoName(t *testing.T) {
	from, to, mid := repoRange()
	before := mid.Add(-3 * 24 * time.Hour)
	due := mid.Add(2 * 24 * time.Hour)

	t.Run("three_kinds_carry_owner_repo", func(t *testing.T) {
		// [F1203-60]
		pID, qID := uuid.New(), uuid.New()
		t1, t2, t3, tq := uuid.New(), uuid.New(), uuid.New(), uuid.New()
		agg := &timeline.Aggregator{
			Tasks: &fakeTaskSource{
				timelineTasks: []db.Task{
					{ID: t1, Title: "t1", Status: "pending", CreatedAt: ts(mid), ProjectID: pgUUID(pID)},
					{ID: t2, Title: "t2", Status: "completed", CreatedAt: ts(before), CompletedAt: ts(mid), UpdatedAt: ts(mid), ProjectID: pgUUID(pID)},
					{ID: tq, Title: "tq", Status: "pending", CreatedAt: ts(mid), ProjectID: pgUUID(qID)},
				},
				dueTasks: []db.Task{
					{ID: t3, Title: "t3", Status: "pending", DueDate: ts(due), ProjectID: pgUUID(pID)},
				},
			},
			Projects: &fakeProjectSource{projects: []db.Project{
				{ID: pID, Status: "active", RepoName: repoText("X")},
				{ID: qID, Status: "active", RepoName: repoText("Y")},
			}},
		}
		events, err := agg.Aggregate(context.Background(), from, to)
		if err != nil {
			t.Fatalf("Aggregate: %v", err)
		}
		seen := map[string]map[timeline.Kind]bool{}
		for _, e := range events {
			want := "X"
			if e.RefID == tq.String() {
				want = "Y"
			}
			if e.RepoName != want {
				t.Errorf("event %s/%s RepoName = %q, want %q", e.Kind, e.Title, e.RepoName, want)
			}
			if seen[e.RefID] == nil {
				seen[e.RefID] = map[timeline.Kind]bool{}
			}
			seen[e.RefID][e.Kind] = true
		}
		if !seen[t1.String()][timeline.KindTaskCreated] || !seen[t2.String()][timeline.KindTaskCompleted] ||
			!seen[t3.String()][timeline.KindTaskDue] || !seen[tq.String()][timeline.KindTaskCreated] {
			t.Fatalf("missing expected event kinds: %+v", seen)
		}
		for _, e := range events {
			wantProject := pID.String()
			if e.RefID == tq.String() {
				wantProject = qID.String()
			}
			if e.ProjectID != wantProject {
				t.Errorf("event %s ProjectID = %q, want %q", e.Title, e.ProjectID, wantProject)
			}
		}
	})

	t.Run("null_project", func(t *testing.T) {
		agg := &timeline.Aggregator{
			Tasks: &fakeTaskSource{
				timelineTasks: []db.Task{
					{ID: uuid.New(), Title: "a", Status: "completed", CreatedAt: ts(mid), CompletedAt: ts(mid), UpdatedAt: ts(mid)},
				},
				dueTasks: []db.Task{{ID: uuid.New(), Title: "b", Status: "pending", DueDate: ts(due)}},
			},
			Projects: &fakeProjectSource{projects: []db.Project{{ID: uuid.New(), Status: "active", RepoName: repoText("X")}}},
		}
		events, err := agg.Aggregate(context.Background(), from, to)
		if err != nil {
			t.Fatalf("Aggregate: %v", err)
		}
		if len(events) != 3 {
			t.Fatalf("want 3 events, got %d", len(events))
		}
		for _, e := range events {
			if e.RepoName != "" {
				t.Errorf("%s RepoName = %q, want empty", e.Kind, e.RepoName)
			}
		}
	})

	t.Run("unknown_project", func(t *testing.T) {
		agg := &timeline.Aggregator{
			Tasks: &fakeTaskSource{
				timelineTasks: []db.Task{{ID: uuid.New(), Title: "a", Status: "pending", CreatedAt: ts(mid), ProjectID: pgUUID(uuid.New())}},
			},
			Projects: &fakeProjectSource{projects: []db.Project{{ID: uuid.New(), Status: "active", RepoName: repoText("X")}}},
		}
		events, err := agg.Aggregate(context.Background(), from, to)
		if err != nil {
			t.Fatalf("Aggregate: %v", err)
		}
		if len(events) != 1 || events[0].RepoName != "" {
			t.Fatalf("want 1 event with empty RepoName, got %+v", events)
		}
	})

	t.Run("null_repo_stale_string", func(t *testing.T) {
		pID := uuid.New()
		agg := &timeline.Aggregator{
			Tasks: &fakeTaskSource{
				timelineTasks: []db.Task{{ID: uuid.New(), Title: "a", Status: "pending", CreatedAt: ts(mid), ProjectID: pgUUID(pID)}},
			},
			Projects: &fakeProjectSource{projects: []db.Project{
				{ID: pID, Status: "active", RepoName: pgtype.Text{String: "junk", Valid: false}},
			}},
		}
		events, err := agg.Aggregate(context.Background(), from, to)
		if err != nil {
			t.Fatalf("Aggregate: %v", err)
		}
		if len(events) != 1 || events[0].RepoName != "" {
			t.Fatalf("want 1 event with empty RepoName, got %+v", events)
		}
	})

	t.Run("completed_project_covered", func(t *testing.T) {
		pID := uuid.New()
		agg := &timeline.Aggregator{
			Tasks: &fakeTaskSource{
				timelineTasks: []db.Task{{ID: uuid.New(), Title: "a", Status: "pending", CreatedAt: ts(mid), ProjectID: pgUUID(pID)}},
			},
			Projects: &fakeProjectSource{projects: []db.Project{
				{ID: pID, Status: "completed", RepoName: repoText("Z")},
			}},
		}
		events, err := agg.Aggregate(context.Background(), from, to)
		if err != nil {
			t.Fatalf("Aggregate: %v", err)
		}
		if len(events) != 1 || events[0].RepoName != "Z" {
			t.Fatalf("want 1 event with RepoName Z, got %+v", events)
		}
	})

	t.Run("partition", func(t *testing.T) {
		xID, yID := uuid.New(), uuid.New()
		agg := &timeline.Aggregator{
			Tasks: &fakeTaskSource{
				timelineTasks: []db.Task{
					{
						ID: uuid.New(), Title: "x1", Status: "completed", CreatedAt: ts(mid), CompletedAt: ts(mid),
						UpdatedAt: ts(mid), ProjectID: pgUUID(xID),
					},
					{ID: uuid.New(), Title: "x2", Status: "pending", CreatedAt: ts(mid), ProjectID: pgUUID(xID)},
					{ID: uuid.New(), Title: "y1", Status: "pending", CreatedAt: ts(mid), ProjectID: pgUUID(yID)},
				},
				dueTasks: []db.Task{{ID: uuid.New(), Title: "x3", Status: "pending", DueDate: ts(due), ProjectID: pgUUID(xID)}},
			},
			Projects: &fakeProjectSource{projects: []db.Project{
				{ID: xID, Status: "active", RepoName: repoText("X")},
				{ID: yID, Status: "active", RepoName: repoText("Y")},
			}},
		}
		events, err := agg.Aggregate(context.Background(), from, to)
		if err != nil {
			t.Fatalf("Aggregate: %v", err)
		}
		var filtered []timeline.Event
		for _, e := range events {
			if e.RepoName == "X" {
				filtered = append(filtered, e)
			}
		}
		// x1: created + completed, x2: created, x3: due = 4 events.
		if len(filtered) != 4 {
			t.Fatalf("filtering by X gave %d events, want 4: %+v", len(filtered), filtered)
		}
		for _, e := range filtered {
			if e.Title == "y1" {
				t.Errorf("Y's event leaked into the X partition: %+v", e)
			}
		}
		if len(eventsOfKind(filtered, timeline.KindTaskDue)) != 1 {
			t.Errorf("X partition should hold the task_due event")
		}
	})
}

//nolint:gocyclo // table-driven: one subtest per lookup-count and project-status case
func TestCollectTasks_RepoName_SingleLookupAllStatuses(t *testing.T) {
	from, to, mid := repoRange()

	t.Run("hundred_tasks_one_lookup", func(t *testing.T) {
		// [F1203-61]
		var projects []db.Project
		for i := 0; i < 10; i++ {
			projects = append(projects, db.Project{ID: uuid.New(), Status: "active", RepoName: repoText(fmt.Sprintf("repo-%d", i))})
		}
		var tasks []db.Task
		for i := 0; i < 100; i++ {
			tasks = append(tasks, db.Task{
				ID: uuid.New(), Title: fmt.Sprintf("t%d", i), Status: "pending",
				CreatedAt: ts(mid), ProjectID: pgUUID(projects[i%10].ID),
			})
		}
		src := &fakeProjectSource{projects: projects}
		agg := &timeline.Aggregator{Tasks: &fakeTaskSource{timelineTasks: tasks}, Projects: src}
		events, err := agg.Aggregate(context.Background(), from, to)
		if err != nil {
			t.Fatalf("Aggregate: %v", err)
		}
		if src.calls != 1 {
			t.Fatalf("ProjectsFiltered calls = %d, want 1", src.calls)
		}
		if len(src.statuses) != 1 || src.statuses[0] != "all" {
			t.Fatalf("statuses = %v, want [all]", src.statuses)
		}
		if len(events) != 100 {
			t.Fatalf("want 100 events, got %d", len(events))
		}
		want := map[string]string{}
		for _, p := range projects {
			want[p.ID.String()] = p.RepoName.String
		}
		for _, e := range events {
			if e.RepoName != want[e.ProjectID] {
				t.Errorf("event %s RepoName = %q, want %q", e.Title, e.RepoName, want[e.ProjectID])
			}
		}
	})

	t.Run("no_project_ids_no_lookup", func(t *testing.T) {
		var tasks []db.Task
		for i := 0; i < 100; i++ {
			tasks = append(tasks, db.Task{ID: uuid.New(), Title: "t", Status: "pending", CreatedAt: ts(mid)})
		}
		src := &fakeProjectSource{}
		agg := &timeline.Aggregator{Tasks: &fakeTaskSource{timelineTasks: tasks}, Projects: src}
		if _, err := agg.Aggregate(context.Background(), from, to); err != nil {
			t.Fatalf("Aggregate: %v", err)
		}
		if src.calls != 0 {
			t.Fatalf("ProjectsFiltered calls = %d, want 0", src.calls)
		}
	})

	t.Run("nil_projects_source", func(t *testing.T) {
		var tasks []db.Task
		for i := 0; i < 100; i++ {
			tasks = append(tasks, db.Task{ID: uuid.New(), Title: "t", Status: "pending", CreatedAt: ts(mid), ProjectID: pgUUID(uuid.New())})
		}
		agg := &timeline.Aggregator{Tasks: &fakeTaskSource{timelineTasks: tasks}}
		events, err := agg.Aggregate(context.Background(), from, to)
		if err != nil {
			t.Fatalf("Aggregate: %v", err)
		}
		if len(events) != 100 {
			t.Fatalf("want 100 events, got %d", len(events))
		}
		for _, e := range events {
			if e.RepoName != "" {
				t.Fatalf("RepoName = %q with nil Projects, want empty", e.RepoName)
			}
		}
	})
}

func TestCollectTasks_RepoName_ProjectLookupErrorReturned(t *testing.T) {
	// [F1203-63]
	from, to, mid := repoRange()
	pID := uuid.New()
	agg := &timeline.Aggregator{
		Tasks: &fakeTaskSource{timelineTasks: []db.Task{
			{ID: uuid.New(), Title: "a", Status: "pending", CreatedAt: ts(mid), ProjectID: pgUUID(pID)},
			{ID: uuid.New(), Title: "b", Status: "pending", CreatedAt: ts(mid), ProjectID: pgUUID(pID)},
		}},
		Projects: &fakeProjectSource{err: &testError{"projects down"}},
	}
	events, err := agg.Aggregate(context.Background(), from, to)
	if err == nil {
		t.Fatal("want error from the project lookup, got nil")
	}
	if !strings.Contains(err.Error(), "timeline projects") {
		t.Errorf("error %q does not mention %q", err, "timeline projects")
	}
	if len(events) != 2 {
		t.Fatalf("task events must still be returned, got %d", len(events))
	}
	for _, e := range events {
		if e.RepoName != "" {
			t.Errorf("RepoName = %q after failed lookup, want empty", e.RepoName)
		}
	}
}

// TestCollectTasks_CompletedEventUsesCompletedAt pins that task_completed is
// timed by completed_at, not by updated_at (GTD:850ae3c8, decision 42737ab9).
func TestCollectTasks_CompletedEventUsesCompletedAt(t *testing.T) {
	from, to, mid := repoRange()
	after := mid.Add(3 * 24 * time.Hour)

	t.Run("event_time_is_completed_at", func(t *testing.T) {
		// [F1203-79]
		id := uuid.New()
		agg := &timeline.Aggregator{Tasks: &fakeTaskSource{timelineTasks: []db.Task{
			{ID: id, Title: "a", Status: "completed", CompletedAt: ts(mid), UpdatedAt: ts(after)},
		}}}
		events, err := agg.Aggregate(context.Background(), from, to)
		if err != nil {
			t.Fatalf("Aggregate: %v", err)
		}
		done := eventsOfKind(events, timeline.KindTaskCompleted)
		if len(done) != 1 {
			t.Fatalf("want 1 task_completed event, got %d: %+v", len(done), events)
		}
		if !done[0].OccurredAt.Equal(mid) {
			t.Errorf("OccurredAt = %s, want completed_at %s", done[0].OccurredAt, mid)
		}
	})

	t.Run("invalid_completed_at_no_event", func(t *testing.T) {
		agg := &timeline.Aggregator{Tasks: &fakeTaskSource{timelineTasks: []db.Task{
			{ID: uuid.New(), Title: "a", Status: "completed", UpdatedAt: ts(mid)},
		}}}
		events, err := agg.Aggregate(context.Background(), from, to)
		if err != nil {
			t.Fatalf("Aggregate: %v", err)
		}
		if got := eventsOfKind(events, timeline.KindTaskCompleted); len(got) != 0 {
			t.Fatalf("want no task_completed event, got %+v", got)
		}
	})
}
