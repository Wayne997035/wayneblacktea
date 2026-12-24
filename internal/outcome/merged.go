package outcome

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

// MergedWriteTimeout bounds the outcome writes that follow a task completion;
// a batch shares one deadline. [F1224-149]
const MergedWriteTimeout = 10 * time.Second

// RecordMergedTasks records a success outcome for every task in applied whose
// value is true, i.e. the tasks a merged-PR reconcile really closed. It is
// best-effort: the tasks are already completed, so a failed write is logged
// and the rest continue. Draft finalization and supersession are
// RecordExecutionResult's rules. [F1224-145] [F1224-146] [F1224-148]
func RecordMergedTasks(ctx context.Context, store StoreIface, workspaceID *uuid.UUID, applied map[uuid.UUID]bool) {
	if store == nil {
		return
	}
	for taskID, ok := range applied {
		if !ok {
			continue
		}
		if _, _, _, err := RecordExecutionResult(ctx, store, CreateOutcomeParams{
			WorkspaceID: workspaceID,
			EntityType:  "task",
			EntityID:    taskID,
			Result:      "success",
		}); err != nil {
			slog.Warn("reconcile: recording merged task outcome failed", "task_id", taskID, "err", err)
		}
	}
}
