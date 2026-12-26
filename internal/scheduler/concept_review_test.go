package scheduler

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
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
	d := openCrossBackendSQLiteDB(t, uuid.New())
	env := &conceptReviewEnv{
		db:        d,
		learning:  sqlite.NewLearningStore(d),
		proposals: sqlite.NewProposalStore(d),
		reviewer:  &recordingReviewer{results: []ai.ReviewResult{}},
		recorder:  &fakeRecorder{},
	}
	// The real constructor: a proposal store it does not keep would show here.
	sc, err := New(env.learning, nil, nil, nil, env.reviewer, nil, nil, env.proposals,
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
