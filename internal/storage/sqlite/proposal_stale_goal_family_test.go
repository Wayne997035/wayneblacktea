package sqlite_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

const staleGoalFamilyRetention = 90 * 24 * time.Hour

// TestProposalStore_MarkStaleGoalFamily_DryRunMatchesMark: the dry-run count
// and the real mark select the same rows, and the mark writes reason and
// resolved_at into the right columns. [F1224-103]
func TestProposalStore_MarkStaleGoalFamily_DryRunMatchesMark(t *testing.T) {
	t.Parallel()
	s := openProposalStore(t, ":memory:", "")
	ctx := context.Background()
	now := time.Now().UTC()
	stale := now.AddDate(0, 0, -95)
	fresh := now.AddDate(0, 0, -10)

	var matching []uuid.UUID
	for _, typ := range []string{"goal", "project", "concept", "knowledge", "playbook"} {
		matching = append(matching, importPruneSeed(t, s, typ, taskStatusPending, stale, nil))
	}
	others := map[uuid.UUID]string{
		importPruneSeed(t, s, "task", taskStatusPending, stale, nil):     taskStatusPending,
		importPruneSeed(t, s, "decision", taskStatusPending, stale, nil): taskStatusPending,
		importPruneSeed(t, s, "goal", taskStatusPending, fresh, nil):     taskStatusPending,
		importPruneSeed(t, s, "goal", "accepted", stale, nil):            "accepted",
	}

	dry, err := s.MarkStaleGoalFamilyProposals(ctx, staleGoalFamilyRetention, markReasonGoalFamilyTTLExpired, true)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if dry != int64(len(matching)) {
		t.Errorf("dry-run rows = %d, want %d", dry, len(matching))
	}
	for _, id := range matching {
		if got := rowStatus(t, s, id); got != taskStatusPending {
			t.Errorf("dry run wrote id=%s: status = %q", id, got)
		}
	}

	marked, err := s.MarkStaleGoalFamilyProposals(ctx, staleGoalFamilyRetention, markReasonGoalFamilyTTLExpired, false)
	if err != nil {
		t.Fatalf("mark: %v", err)
	}
	if marked != dry {
		t.Errorf("marked rows = %d, dry-run rows = %d, want equal", marked, dry)
	}
	for _, id := range matching {
		row, err := s.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get %s: %v", id, err)
		}
		if got := rowStatus(t, s, id); got != proposalStatusRejected {
			t.Errorf("id=%s: status = %q, want %q", id, got, proposalStatusRejected)
		}
		if row.Reason.String != markReasonGoalFamilyTTLExpired {
			t.Errorf("id=%s: reason = %q, want %q", id, row.Reason.String, markReasonGoalFamilyTTLExpired)
		}
		if !row.ResolvedAt.Valid {
			t.Errorf("id=%s: resolved_at is empty", id)
		}
	}
	for id, want := range others {
		if got := rowStatus(t, s, id); got != want {
			t.Errorf("non-matching id=%s: status = %q, want %q", id, got, want)
		}
	}
}

// TestProposalStore_MarkStaleGoalFamily_EmptyTable: both modes return zero and
// no error. [F1224-103]
func TestProposalStore_MarkStaleGoalFamily_EmptyTable(t *testing.T) {
	t.Parallel()
	s := openProposalStore(t, ":memory:", "")
	for _, dryRun := range []bool{true, false} {
		rows, err := s.MarkStaleGoalFamilyProposals(
			context.Background(), staleGoalFamilyRetention, markReasonGoalFamilyTTLExpired, dryRun,
		)
		if err != nil || rows != 0 {
			t.Errorf("dryRun=%v: rows = %d, err = %v, want 0 and nil", dryRun, rows, err)
		}
	}
}
