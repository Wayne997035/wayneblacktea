package ai_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/google/uuid"
)

type cannedReviewProvider struct {
	reply string
	err   error
}

func (cannedReviewProvider) Name() string { return "canned" }

func (p cannedReviewProvider) CompleteJSON(context.Context, llm.JSONRequest) (string, error) {
	return p.reply, p.err
}

// The scheduler records a failed run on nil only, so "no usable answer" and
// "nothing to change" must stay apart. [F1224-453]
func TestReviewConcepts_NilMeansFailed(t *testing.T) {
	sent := []ai.ReviewInput{{ID: uuid.New(), Title: "t", Content: "c"}}
	cases := []struct {
		name     string
		provider cannedReviewProvider
		in       []ai.ReviewInput
		wantNil  bool
	}{
		{"provider error", cannedReviewProvider{err: errors.New("down")}, sent, true},
		{"no providers", cannedReviewProvider{err: llm.ErrNoProviders}, sent, true},
		{"bad JSON", cannedReviewProvider{reply: "not json"}, sent, true},
		{"nothing sent", cannedReviewProvider{reply: "[]"}, nil, true},
		{"empty answer", cannedReviewProvider{reply: "[]"}, sent, false},
		{
			"every row filtered out",
			cannedReviewProvider{reply: `[{"id":"` + sent[0].ID.String() + `","status":"nonsense"},` +
				`{"id":"` + uuid.NewString() + `","status":"mastered"}]`},
			sent, false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ai.NewConceptReviewerFromLLM(tc.provider).ReviewConcepts(context.Background(), tc.in)
			if (got == nil) != tc.wantNil || len(got) != 0 {
				t.Errorf("ReviewConcepts = %#v, want nil %v and no rows", got, tc.wantNil)
			}
		})
	}
}
