package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
)

// recordingReviewer keeps every batch it was given and answers with results.
type recordingReviewer struct {
	got     [][]ai.ReviewInput
	results []ai.ReviewResult
}

func (r *recordingReviewer) ReviewConcepts(_ context.Context, in []ai.ReviewInput) []ai.ReviewResult {
	r.got = append(r.got, slices.Clone(in))
	return r.results
}

// conceptReviewEnv is the job over a real SQLite database.
type conceptReviewEnv struct {
	db        *sqlite.DB
	learning  *sqlite.LearningStore
	proposals *sqlite.ProposalStore
	reviewer  *recordingReviewer
	recorder  *fakeRecorder
	sc        *Scheduler
}

func newConceptReviewEnv(t *testing.T) *conceptReviewEnv {
	t.Helper()
	reviewer := &recordingReviewer{results: []ai.ReviewResult{}}
	env := newConceptReviewEnvWith(t, reviewer)
	env.reviewer = reviewer
	return env
}

func newConceptReviewEnvWith(t *testing.T, reviewer ai.ConceptReviewerIface) *conceptReviewEnv {
	t.Helper()
	d := openCrossBackendSQLiteDB(t, uuid.New())
	env := &conceptReviewEnv{
		db:        d,
		learning:  sqlite.NewLearningStore(d),
		proposals: sqlite.NewProposalStore(d),
		recorder:  &fakeRecorder{},
	}
	// The real constructor: a proposal store it does not keep would show here.
	sc, err := New(env.learning, nil, nil, nil, reviewer, nil, nil, env.proposals,
		nil, nil, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	sc.SetFailureRecorder(env.recorder)
	env.sc = sc
	return env
}

// concept creates an active concept that has been reviewed reviewCount times
// and returns what the model should be shown for it.
func (e *conceptReviewEnv) concept(t *testing.T, title string, reviewCount int, stability float64) ai.ReviewInput {
	t.Helper()
	ctx := context.Background()
	c, err := e.learning.CreateConcept(ctx, title, "content of "+title, []string{"tag"})
	if err != nil {
		t.Fatalf("CreateConcept: %v", err)
	}
	if err := e.db.ExecContext(ctx, `UPDATE review_schedule SET review_count = ?, stability = ? WHERE concept_id = ?`,
		reviewCount, stability, c.ID.String()); err != nil {
		t.Fatalf("set review count: %v", err)
	}
	return ai.ReviewInput{ID: c.ID, Title: c.Title, Content: c.Content, ReviewCount: reviewCount, Stability: stability}
}

func (e *conceptReviewEnv) conceptRows(t *testing.T) []db.Concept {
	t.Helper()
	rows, err := e.learning.ListConcepts(context.Background(), 100)
	if err != nil {
		t.Fatalf("ListConcepts: %v", err)
	}
	return rows
}

// raised returns the concept_status proposals keyed by the concept they name.
func (e *conceptReviewEnv) raised(t *testing.T) map[string][]db.PendingProposal {
	t.Helper()
	rows, err := e.proposals.ListAll(context.Background(), "concept_status", db.UnboundedRowLimit)
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	out := map[string][]db.PendingProposal{}
	for _, row := range rows {
		var p proposal.ConceptStatusPayload
		if err := json.Unmarshal(row.Payload, &p); err != nil {
			t.Fatalf("payload %s: %v", row.Payload, err)
		}
		out[p.SourceEntityID] = append(out[p.SourceEntityID], row)
	}
	return out
}

func assertRaised(t *testing.T, row db.PendingProposal, want map[string]any) {
	t.Helper()
	if row.Type != "concept_status" || row.Status != pendingStatus || row.ProposedBy.String != "scheduler:concept_review" {
		t.Errorf("row type=%q status=%q proposed_by=%q", row.Type, row.Status, row.ProposedBy.String)
	}
	var got map[string]any
	if err := json.Unmarshal(row.Payload, &got); err != nil {
		t.Fatalf("payload %s: %v", row.Payload, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("payload = %v, want %v", got, want)
	}
}

// [F1224-692] The weekly review raises proposals and changes no concept.
func TestConceptReview_ProposesInsteadOfWriting(t *testing.T) {
	env := newConceptReviewEnv(t)
	first := env.concept(t, "first", 12, 4.5)
	second := env.concept(t, "second", 9, 3.5)
	third := env.concept(t, "third", 7, 2.5)
	env.reviewer.results = []ai.ReviewResult{
		{ID: first.ID, NewStatus: "mastered"},
		{ID: second.ID, NewStatus: "not_helpful"},
		{ID: third.ID, NewStatus: "active"},
		{ID: uuid.New(), NewStatus: "mastered"},
		{ID: first.ID, NewStatus: "not_helpful"},
	}
	before := env.conceptRows(t)

	env.sc.weeklyAIConceptReview()

	if len(env.reviewer.got) != 1 || !slices.Equal(env.reviewer.got[0], []ai.ReviewInput{first, second, third}) {
		t.Errorf("model got %+v, want the three concepts as stored", env.reviewer.got)
	}
	raised := env.raised(t)
	if len(raised) != 2 || len(raised[first.ID.String()]) != 1 || len(raised[second.ID.String()]) != 1 {
		t.Fatalf("raised = %+v, want exactly one each for the first two", raised)
	}
	assertRaised(t, raised[first.ID.String()][0], map[string]any{
		"source_entity_id": first.ID.String(), "title": "first", "new_status": "mastered", "review_count": float64(12),
	})
	assertRaised(t, raised[second.ID.String()][0], map[string]any{
		"source_entity_id": second.ID.String(), "title": "second", "new_status": "not_helpful", "review_count": float64(9),
	})
	if after := env.conceptRows(t); !reflect.DeepEqual(after, before) {
		t.Errorf("concepts changed:\nbefore %+v\nafter  %+v", before, after)
	}
	if len(env.recorder.got) != 0 {
		t.Errorf("failures = %q, want none", env.recorder.actions())
	}
}

// raisedEarlier stores a proposal about conceptID as an earlier run would have.
func (e *conceptReviewEnv) raisedEarlier(t *testing.T, conceptID uuid.UUID) uuid.UUID {
	t.Helper()
	payload, err := json.Marshal(proposal.ConceptStatusPayload{
		SourceEntityID: conceptID.String(), Title: "t", NewStatus: "mastered", ReviewCount: 6,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	row, err := e.proposals.Create(context.Background(), proposal.CreateParams{
		Type: proposal.TypeConceptStatus, Payload: payload, ProposedBy: "scheduler:concept_review",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return row.ID
}

// rejected turns the proposal down the way the user does, age ago.
func (e *conceptReviewEnv) rejected(t *testing.T, id uuid.UUID, age time.Duration) {
	t.Helper()
	if _, err := e.proposals.Resolve(context.Background(), id, proposal.StatusRejected); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if err := e.db.ExecContext(context.Background(), `UPDATE pending_proposals SET resolved_at = ? WHERE id = ?`,
		sqliteTimeArg(time.Now().Add(-age)), id.String()); err != nil {
		t.Fatalf("backdate: %v", err)
	}
}

// [F1224-693] A pending proposal, or one the user turned down less than 90 days
// ago, keeps its concept away from the model.
func TestConceptReview_DoesNotRaiseAgain(t *testing.T) {
	const day = 24 * time.Hour
	cases := []struct {
		name  string
		prior func(t *testing.T, e *conceptReviewEnv, conceptID uuid.UUID)
		sent  bool
	}{
		{"pending", func(t *testing.T, e *conceptReviewEnv, id uuid.UUID) { e.raisedEarlier(t, id) }, false},
		{"refused 89 days ago", func(t *testing.T, e *conceptReviewEnv, id uuid.UUID) {
			e.rejected(t, e.raisedEarlier(t, id), 89*day)
		}, false},
		{"refused 91 days ago", func(t *testing.T, e *conceptReviewEnv, id uuid.UUID) {
			e.rejected(t, e.raisedEarlier(t, id), 91*day)
		}, true},
		{"expired yesterday", func(t *testing.T, e *conceptReviewEnv, id uuid.UUID) {
			p := e.raisedEarlier(t, id)
			e.rejected(t, p, day)
			if err := e.db.ExecContext(context.Background(),
				`UPDATE pending_proposals SET reason = 'expired by scheduler' WHERE id = ?`, p.String()); err != nil {
				t.Fatalf("set reason: %v", err)
			}
		}, true},
		{"another concept refused", func(t *testing.T, e *conceptReviewEnv, _ uuid.UUID) {
			e.rejected(t, e.raisedEarlier(t, uuid.New()), day)
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newConceptReviewEnv(t)
			c := env.concept(t, "c", 8, 3)
			tc.prior(t, env, c.ID)

			env.sc.weeklyAIConceptReview()

			if !tc.sent {
				if len(env.reviewer.got) != 0 || len(env.recorder.got) != 0 {
					t.Errorf("model calls = %d, failures = %q, want none of either",
						len(env.reviewer.got), env.recorder.actions())
				}
				return
			}
			if len(env.reviewer.got) != 1 || !slices.Equal(env.reviewer.got[0], []ai.ReviewInput{c}) {
				t.Errorf("model got %+v, want the concept", env.reviewer.got)
			}
		})
	}
	// A refusal that the daily cleanup had already deleted could not be seen.
	if conceptRefusalWindow > pendingProposalsResolvedRetentionDuration {
		t.Errorf("refusal window %v outlives resolved rows (%v)",
			conceptRefusalWindow, pendingProposalsResolvedRetentionDuration)
	}
}

// recordingLLM keeps what the real reviewer sends out.
type recordingLLM struct{ users []string }

func (*recordingLLM) Name() string { return "fake" }

func (l *recordingLLM) CompleteJSON(_ context.Context, req llm.JSONRequest) (string, error) {
	l.users = append(l.users, req.User)
	return "[]", nil
}

// [F1224-693] Concepts already raised must not fill the 50 places of a run.
func TestConceptReview_WithheldDoNotCrowdOut(t *testing.T) {
	client := &recordingLLM{}
	env := newConceptReviewEnvWith(t, ai.NewConceptReviewerFromLLM(client))
	for i := range 50 {
		env.raisedEarlier(t, env.concept(t, fmt.Sprintf("raised-%d", i), 100-i, 3).ID)
	}
	last := env.concept(t, "last", 5, 3)

	env.sc.weeklyAIConceptReview()

	if len(client.users) != 1 {
		t.Fatalf("model calls = %d, want 1", len(client.users))
	}
	var sent []ai.ReviewInput
	if err := json.Unmarshal([]byte(client.users[0]), &sent); err != nil {
		t.Fatalf("sent %q: %v", client.users[0], err)
	}
	if !slices.Equal(sent, []ai.ReviewInput{last}) {
		t.Errorf("sent %+v, want only the 51st concept", sent)
	}
}

// flakyProposals fails ListAll, or the first Create, of a real store.
type flakyProposals struct {
	proposal.StoreIface
	listErr        error
	createFailures int
}

func (f *flakyProposals) ListAll(ctx context.Context, typ string, limit int32) ([]db.PendingProposal, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.StoreIface.ListAll(ctx, typ, limit)
}

func (f *flakyProposals) Create(ctx context.Context, p proposal.CreateParams) (*db.PendingProposal, error) {
	if f.createFailures > 0 {
		f.createFailures--
		return nil, errStoreFailure
	}
	return f.StoreIface.Create(ctx, p)
}

// [F1224-694] A run that cannot store its proposals records a failure, and does
// not pay for the model when it could not store them anyway.
func TestConceptReview_FailuresRecorded(t *testing.T) {
	const wantAction = "job_failed:weekly-ai-concept-review"
	noModelCall := func(t *testing.T, env *conceptReviewEnv) {
		t.Helper()
		env.sc.weeklyAIConceptReview()
		if len(env.reviewer.got) != 0 || !slices.Equal(env.recorder.actions(), []string{wantAction}) {
			t.Errorf("model calls = %d, failures = %q, want 0 and one", len(env.reviewer.got), env.recorder.actions())
		}
	}
	t.Run("no proposal store", func(t *testing.T) {
		env := newConceptReviewEnv(t)
		env.concept(t, "c", 8, 3)
		env.sc.proposals = nil
		noModelCall(t, env)
	})
	t.Run("proposals cannot be listed", func(t *testing.T) {
		env := newConceptReviewEnv(t)
		env.concept(t, "c", 8, 3)
		env.sc.proposals = &flakyProposals{StoreIface: env.proposals, listErr: errStoreFailure}
		noModelCall(t, env)
	})
	t.Run("the first of two cannot be stored", func(t *testing.T) {
		env := newConceptReviewEnv(t)
		first := env.concept(t, "secret-title-one", 9, 3)
		second := env.concept(t, "secret-title-two", 8, 3)
		env.reviewer.results = []ai.ReviewResult{
			{ID: first.ID, NewStatus: "mastered"}, {ID: second.ID, NewStatus: "mastered"},
		}
		env.sc.proposals = &flakyProposals{StoreIface: env.proposals, createFailures: 1}
		log := captureSlog(t)

		env.sc.weeklyAIConceptReview()

		if !slices.Equal(env.recorder.actions(), []string{wantAction}) {
			t.Errorf("failures = %q, want one", env.recorder.actions())
		}
		if raised := env.raised(t); len(raised) != 1 || len(raised[second.ID.String()]) != 1 {
			t.Errorf("raised = %+v, want only the second", raised)
		}
		if strings.Contains(log.String(), "secret-title") {
			t.Errorf("a concept title reached the log:\n%s", log.String())
		}
	})
}
