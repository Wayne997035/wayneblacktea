package scheduler

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/learning"
	"github.com/Wayne997035/wayneblacktea/v2/internal/notion"
	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// errSecret stands for an error text that carries a credential.
var errSecret = errors.New(`post "https://secret@x": connection refused`)

type recordedFailure struct {
	actor, action, notes string
	projectID            *uuid.UUID
	ctxErr               error
	hasDeadline          bool
	left                 time.Duration
}

type fakeRecorder struct {
	got []recordedFailure
	err error
}

func (r *fakeRecorder) LogActivity(ctx context.Context, actor, action string, projectID *uuid.UUID, notes string) error {
	rec := recordedFailure{actor: actor, action: action, notes: notes, projectID: projectID, ctxErr: ctx.Err()}
	if deadline, ok := ctx.Deadline(); ok {
		rec.hasDeadline, rec.left = true, time.Until(deadline)
	}
	r.got = append(r.got, rec)
	return r.err
}

func (r *fakeRecorder) actions() []string {
	out := make([]string, 0, len(r.got))
	for _, g := range r.got {
		out = append(out, g.action)
	}
	return out
}

type fakeNotionWriter struct {
	calls int
	err   error
}

func (w *fakeNotionWriter) UpsertDailyPage(context.Context, *notion.DailyBriefing) error {
	w.calls++
	return w.err
}

// fakeBriefingStores is empty; with tasksErr the briefing cannot be built.
type fakeBriefingStores struct{ tasksErr error }

func (f fakeBriefingStores) Tasks(context.Context, *uuid.UUID) ([]db.Task, error) {
	return nil, f.tasksErr
}

func (fakeBriefingStores) DueReviews(context.Context, int) ([]learning.DueReview, error) {
	return nil, nil
}

func (fakeBriefingStores) ListPending(context.Context) ([]db.PendingProposal, error) {
	return nil, nil
}

func (fakeBriefingStores) All(context.Context, int32) ([]db.Decision, error) { return nil, nil }

func (fakeBriefingStores) WeeklyProgress(context.Context) (int64, int64, error) { return 0, 0, nil }

// failingPruneStore fails both SQLite prune steps.
type failingPruneStore struct{}

func (failingPruneStore) MarkAndDeleteStaleProposals(
	context.Context, time.Duration, time.Duration, time.Duration, string,
) (int64, int64, error) {
	return 0, 0, errSecret
}

func (failingPruneStore) MarkStaleGoalFamilyProposals(context.Context, time.Duration, string, bool) (int64, error) {
	return 0, errSecret
}

// unreachablePool fails every statement without needing a database.
func unreachablePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/x?sslmode=disable&connect_timeout=2")
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func setGoalFamilyDryRun(t *testing.T, v bool) {
	t.Helper()
	prev := pendingProposalsGoalFamilyTTLDryRun
	pendingProposalsGoalFamilyTTLDryRun = v
	t.Cleanup(func() { pendingProposalsGoalFamilyTTLDryRun = prev })
}

func reviewableConcepts() []learning.ConceptForReview {
	return []learning.ConceptForReview{{ID: uuid.New(), Title: "t", Content: "c", ReviewCount: 9, Stability: 4}}
}

// [F1224-452]
func TestJobFailure_RecordsNameOnly(t *testing.T) {
	writer := &fakeNotionWriter{err: errSecret}
	rec := &fakeRecorder{}
	s := &Scheduler{notion: writer, briefingStores: fakeBriefingStores{}}
	s.SetFailureRecorder(rec)

	s.sendDailyNotionBriefing()

	if writer.calls != 1 || len(rec.got) != 1 {
		t.Fatalf("upserts = %d, records = %+v, want 1 and 1", writer.calls, rec.got)
	}
	got := rec.got[0]
	if got.actor != "scheduler" || got.action != "job_failed:daily-notion-briefing" || got.projectID != nil {
		t.Errorf("record = %+v", got)
	}
	if got.notes != "" {
		t.Errorf("notes = %q, want empty: error text can carry credentials", got.notes)
	}
	if got.ctxErr != nil || !got.hasDeadline || got.left <= 0 || got.left > 5*time.Second {
		t.Errorf("context: err %v, deadline %v, %v left, want a live one within 5s",
			got.ctxErr, got.hasDeadline, got.left)
	}
}

// [F1224-452]
func TestJobFailure_RecorderProblemsAreHarmless(t *testing.T) {
	run := func(t *testing.T, rec FailureRecorder) {
		t.Helper()
		writer := &fakeNotionWriter{err: errSecret}
		s := &Scheduler{notion: writer, briefingStores: fakeBriefingStores{}}
		if rec != nil {
			s.SetFailureRecorder(rec)
		}
		s.sendDailyNotionBriefing()
		if writer.calls != 1 {
			t.Errorf("upserts = %d, want 1", writer.calls)
		}
	}
	t.Run("no recorder", func(t *testing.T) { run(t, nil) })
	t.Run("recorder fails", func(t *testing.T) {
		buf := captureSlog(t)
		rec := &fakeRecorder{err: errStoreFailure}
		run(t, rec)
		if len(rec.got) != 1 || !strings.Contains(buf.String(), "recording a job failure failed") {
			t.Errorf("records = %d, log:\n%s", len(rec.got), buf.String())
		}
	})
}

type failureCase struct {
	name  string
	setup func(t *testing.T) (*Scheduler, func(*Scheduler))
	job   string
	times int
}

func reviewReminderCases() []failureCase {
	run := (*Scheduler).sendDailyReviewReminder
	const job = "daily-review-reminder"
	return []failureCase{
		{"reminder: count fails", func(*testing.T) (*Scheduler, func(*Scheduler)) {
			return &Scheduler{learning: &stubLearningStore{dueCountErr: errStoreFailure}}, run
		}, job, 1},
		{"reminder: send fails", func(*testing.T) (*Scheduler, func(*Scheduler)) {
			return &Scheduler{learning: &stubLearningStore{dueCount: 1}, discord: &stubDiscordSender{sendErr: errSecret}}, run
		}, job, 1},
	}
}

func notionBriefingCases() []failureCase {
	run := (*Scheduler).sendDailyNotionBriefing
	const job = "daily-notion-briefing"
	return []failureCase{
		{"briefing: build fails", func(*testing.T) (*Scheduler, func(*Scheduler)) {
			return &Scheduler{notion: &fakeNotionWriter{}, briefingStores: fakeBriefingStores{tasksErr: errSecret}}, run
		}, job, 1},
		{"briefing: upsert fails", func(*testing.T) (*Scheduler, func(*Scheduler)) {
			return &Scheduler{notion: &fakeNotionWriter{err: errSecret}, briefingStores: fakeBriefingStores{}}, run
		}, job, 1},
	}
}

func pruneCases() []failureCase {
	run := (*Scheduler).runDailyPendingProposalsPrune
	const job = "daily-pending-proposals-prune"
	pg := func(dryRun bool) func(*testing.T) (*Scheduler, func(*Scheduler)) {
		return func(t *testing.T) (*Scheduler, func(*Scheduler)) {
			setGoalFamilyDryRun(t, dryRun)
			return &Scheduler{disciplinePool: unreachablePool(t)}, run
		}
	}
	// Three failed steps each: task mark, goal-family step, delete.
	return []failureCase{
		{"prune pg: every step fails", pg(false), job, 3},
		{"prune pg: every step fails, dry run", pg(true), job, 3},
		{"prune sqlite: every step fails", func(*testing.T) (*Scheduler, func(*Scheduler)) {
			return &Scheduler{pendingProposalsPruneSQLite: failingPruneStore{}}, run
		}, job, 2},
	}
}

func conceptReviewCases() []failureCase {
	run := (*Scheduler).weeklyAIConceptReview
	const job = "weekly-ai-concept-review"
	return []failureCase{
		{"review: list fails", func(*testing.T) (*Scheduler, func(*Scheduler)) {
			store := &stubLearningStore{forAIReviewErr: errStoreFailure}
			return &Scheduler{learning: store, proposals: &stubProposalStore{}}, run
		}, job, 1},
		{"review: the model gave nothing", func(*testing.T) (*Scheduler, func(*Scheduler)) {
			store := &stubLearningStore{forAIReviewConcepts: reviewableConcepts()}
			return &Scheduler{learning: store, reviewer: &stubReviewer{}, proposals: &stubProposalStore{}}, run
		}, job, 1},
		{"review: proposal create fails", func(*testing.T) (*Scheduler, func(*Scheduler)) {
			concepts := reviewableConcepts()
			store := &stubLearningStore{forAIReviewConcepts: concepts}
			reviewer := &stubReviewer{results: []ai.ReviewResult{{ID: concepts[0].ID, NewStatus: "mastered"}}}
			proposals := &stubProposalStore{createErr: errStoreFailure}
			return &Scheduler{learning: store, reviewer: reviewer, proposals: proposals}, run
		}, job, 1},
	}
}

// Every failure branch of the four watched jobs that can be reached without a
// database records it. The timezone branch has no way to be triggered.
// [F1224-453]
func TestJobFailure_EveryWatchedJobRecords(t *testing.T) {
	cases := slices.Concat(reviewReminderCases(), notionBriefingCases(), pruneCases(), conceptReviewCases())
	covered := map[string]bool{}
	for _, tc := range cases {
		covered[tc.job] = true
		t.Run(tc.name, func(t *testing.T) {
			s, run := tc.setup(t)
			rec := &fakeRecorder{}
			s.SetFailureRecorder(rec)
			run(s)
			want := slices.Repeat([]string{"job_failed:" + tc.job}, tc.times)
			if !slices.Equal(rec.actions(), want) {
				t.Errorf("actions = %q, want %q", rec.actions(), want)
			}
			for _, g := range rec.got {
				if g.actor != "scheduler" || g.notes != "" || g.projectID != nil {
					t.Errorf("record = %+v, want name only", g)
				}
			}
		})
	}
	for _, job := range today.WatchedJobs {
		if !covered[job] {
			t.Errorf("watched job %q has no failure case", job)
		}
	}
	t.Run("prune pg: delete times out", pruneDeleteTimesOut)
}

// pruneDeleteTimesOut needs Postgres: the mark step has to succeed and the
// delete has to run out of time.
func pruneDeleteTimesOut(t *testing.T) {
	pool := openSchedulerTestPgPool(t)
	ctx := context.Background()
	id := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO pending_proposals (id, type, payload, status, created_at)
		VALUES ($1, 'task', '{}'::jsonb, 'pending', $2)`, id, time.Now().UTC().AddDate(0, 0, -31)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, "DELETE FROM pending_proposals WHERE id = $1", id) })

	prevTimeout, prevHook := pendingProposalsPruneTimeout, pendingProposalsPruneBetweenSteps
	pendingProposalsPruneTimeout = 500 * time.Millisecond
	pendingProposalsPruneBetweenSteps = func(c context.Context) { <-c.Done() }
	t.Cleanup(func() {
		pendingProposalsPruneTimeout, pendingProposalsPruneBetweenSteps = prevTimeout, prevHook
	})
	buf := captureSlog(t)
	rec := &fakeRecorder{}
	s := &Scheduler{disciplinePool: pool}
	s.SetFailureRecorder(rec)

	s.runDailyPendingProposalsPrune()

	if !strings.Contains(buf.String(), "mark succeeded but delete timed out") {
		t.Fatalf("the delete did not time out, log:\n%s", buf.String())
	}
	if want := []string{"job_failed:daily-pending-proposals-prune"}; !slices.Equal(rec.actions(), want) {
		t.Errorf("actions = %q, want %q", rec.actions(), want)
	}
}

// Nothing configured, nothing to do and a successful run are not failures.
// [F1224-453]
func TestJobFailure_SkipIsNotFailure(t *testing.T) {
	cases := []struct {
		name string
		s    *Scheduler
		run  func(*Scheduler)
	}{
		{
			"reminder: discord not configured",
			&Scheduler{learning: &stubLearningStore{dueCount: 3}},
			(*Scheduler).sendDailyReviewReminder,
		},
		{
			"reminder: sent",
			&Scheduler{learning: &stubLearningStore{dueCount: 3}, discord: &stubDiscordSender{}},
			(*Scheduler).sendDailyReviewReminder,
		},
		{
			"briefing: written",
			&Scheduler{notion: &fakeNotionWriter{}, briefingStores: fakeBriefingStores{}},
			(*Scheduler).sendDailyNotionBriefing,
		},
		{"prune: no backend", &Scheduler{}, (*Scheduler).runDailyPendingProposalsPrune},
		{
			"prune sqlite: no goal-family support",
			&Scheduler{pendingProposalsPruneSQLite: &stubPendingProposalsPruneStore{}},
			(*Scheduler).runDailyPendingProposalsPrune,
		},
		{"review: no concepts", &Scheduler{learning: &stubLearningStore{}}, (*Scheduler).weeklyAIConceptReview},
		{
			"review: nothing to change",
			&Scheduler{
				learning:  &stubLearningStore{forAIReviewConcepts: reviewableConcepts()},
				reviewer:  &stubReviewer{results: []ai.ReviewResult{}},
				proposals: &stubProposalStore{},
			},
			(*Scheduler).weeklyAIConceptReview,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &fakeRecorder{}
			tc.s.SetFailureRecorder(rec)
			tc.run(tc.s)
			if len(rec.got) != 0 {
				t.Errorf("records = %q, want none", rec.actions())
			}
		})
	}
}
