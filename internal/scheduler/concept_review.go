package scheduler

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/learning"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/google/uuid"
)

// conceptReviewProposer marks the proposals of the weekly concept review. The
// "scheduler:" prefix is what lets the daily cleanup expire them.
const conceptReviewProposer = "scheduler:concept_review"

// proposeConceptStatuses raises one pending concept_status proposal for each
// result that asks for a change to a concept in concepts, at most one per
// concept, and returns how many it created. It changes no concept. Title and
// review count come from concepts, never from the model. [F1224-692]
func (s *Scheduler) proposeConceptStatuses(
	ctx context.Context, concepts []learning.ConceptForReview, results []ai.ReviewResult,
) int {
	sent := make(map[uuid.UUID]learning.ConceptForReview, len(concepts))
	for _, c := range concepts {
		sent[c.ID] = c
	}
	created := 0
	for _, res := range results {
		if res.NewStatus != proposal.ConceptStatusMastered && res.NewStatus != proposal.ConceptStatusNotHelpful {
			continue
		}
		c, ok := sent[res.ID]
		if !ok {
			continue
		}
		delete(sent, res.ID) // a second result for the same concept is ignored
		if err := s.proposeConceptStatus(ctx, c, res.NewStatus); err != nil {
			slog.Warn("weekly AI concept review: creating proposal failed",
				"concept_id", res.ID, "new_status", res.NewStatus, "err", err)
			s.jobFailed(ctx, weeklyAIConceptReviewJobName)
			continue
		}
		created++
		slog.Info("weekly AI concept review: status change proposed", "concept_id", res.ID, "new_status", res.NewStatus)
	}
	return created
}

func (s *Scheduler) proposeConceptStatus(ctx context.Context, c learning.ConceptForReview, newStatus string) error {
	payload, err := json.Marshal(proposal.ConceptStatusPayload{
		SourceEntityID: c.ID.String(),
		Title:          c.Title,
		NewStatus:      newStatus,
		ReviewCount:    c.ReviewCount,
	})
	if err != nil {
		return err
	}
	_, err = s.proposals.Create(ctx, proposal.CreateParams{
		Type:       proposal.TypeConceptStatus,
		Payload:    payload,
		ProposedBy: conceptReviewProposer,
	})
	return err
}
