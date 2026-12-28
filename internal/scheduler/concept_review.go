package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/learning"
	"github.com/Wayne997035/wayneblacktea/v3/internal/proposal"
	"github.com/google/uuid"
)

// conceptReviewProposer marks the proposals of the weekly concept review. The
// "scheduler:" prefix is what lets the daily cleanup expire them.
const conceptReviewProposer = "scheduler:concept_review"

// conceptRefusalWindow is how long a concept the user turned down is left
// alone. Resolved rows are deleted after the same time, so a longer window
// could not be kept. [F1224-693]
const conceptRefusalWindow = 90 * 24 * time.Hour

// withheldConcepts returns the concepts that must not be raised again, from the
// concept_status proposals in rows: one still pending, or one the user turned
// down within conceptRefusalWindow. A rejected row with a reason was expired by
// the cleanup job, so the user never answered it. Accepted rows need nothing:
// their concept is no longer active. [F1224-693]
func withheldConcepts(rows []db.PendingProposal, now time.Time) map[uuid.UUID]struct{} {
	withheld := map[uuid.UUID]struct{}{}
	for _, row := range rows {
		pending := row.Status == string(proposal.StatusPending)
		refused := row.Status == string(proposal.StatusRejected) && row.Reason.String == "" &&
			row.ResolvedAt.Valid && now.Sub(row.ResolvedAt.Time) < conceptRefusalWindow
		if !pending && !refused {
			continue
		}
		id, _, err := proposal.DecodeConceptStatusPayload(row.Payload)
		if err != nil {
			continue
		}
		withheld[id] = struct{}{}
	}
	return withheld
}

// conceptsToReview drops from concepts those that must not be raised again. It
// runs before the model is asked: a concept stays active while its proposal
// waits, so it would otherwise be paid for every week and keep others out of
// the reviewer's batch. ok is false when the proposals could not be read.
// [F1224-693]
func (s *Scheduler) conceptsToReview(
	ctx context.Context, concepts []learning.ConceptForReview,
) (kept []learning.ConceptForReview, ok bool) {
	rows, err := s.proposals.ListAll(ctx, string(proposal.TypeConceptStatus), db.UnboundedRowLimit)
	if err != nil {
		slog.Warn("weekly AI concept review: listing earlier proposals failed", "err", err)
		return nil, false
	}
	withheld := withheldConcepts(rows, time.Now())
	return slices.DeleteFunc(slices.Clone(concepts), func(c learning.ConceptForReview) bool {
		_, skip := withheld[c.ID]
		return skip
	}), true
}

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
		return fmt.Errorf("encoding concept_status payload: %w", err)
	}
	if _, err := s.proposals.Create(ctx, proposal.CreateParams{
		Type:       proposal.TypeConceptStatus,
		Payload:    payload,
		ProposedBy: conceptReviewProposer,
	}); err != nil {
		return fmt.Errorf("creating concept_status proposal: %w", err)
	}
	return nil
}
