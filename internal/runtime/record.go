package runtime

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/trace"
)

// RecordedCall is one model call of a run that did not go through RunLoop.
type RecordedCall struct {
	StartedAt, FinishedAt     time.Time
	ErrorCode                 string // empty when the call succeeded
	Provider, Model           string
	InputTokens, OutputTokens int
	CostMicroUSD              int64 // 0 when the price is unknown
}

// RecordRun stores a finished run and its trace spans. An error means the run
// row was not written; spans that could not be written are only logged. It has
// its own deadline, so a cancelled ctx still gets the run recorded. No
// runtime_turns rows are written: the run history does not read them.
// [F1224-598]
func RecordRun(ctx context.Context, store StoreIface, run Run, calls []RecordedCall) error {
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), persistTimeout)
	defer cancel()

	if err := store.PersistRun(pctx, run); err != nil {
		return fmt.Errorf("runtime: record run: %w", err)
	}
	spans := recordedSpans(run, calls)
	if err := store.InsertSpans(pctx, spans); err != nil {
		slog.Warn("runtime: persist spans failed", "run_id", run.ID, "count", len(spans), "error", err)
	}
	return nil
}

// recordedSpans is buildSpans for calls that do not end the run when they fail:
// a failed model_call keeps its own error code instead of the run's, and has no
// finish reason. [F1224-598]
func recordedSpans(run Run, calls []RecordedCall) []trace.Span {
	records := make([]callRecord, len(calls))
	for i, c := range calls {
		records[i] = callRecord{
			started: c.StartedAt, finished: c.FinishedAt, ok: c.ErrorCode == "",
			provider: c.Provider, model: c.Model,
			usage: turnUsage{InputTokens: c.InputTokens, OutputTokens: c.OutputTokens, CostMicroUSD: c.CostMicroUSD},
		}
	}
	spans := buildSpans(RunParams{}, run, records)
	for i := range spans {
		if spans[i].Type != trace.SpanModelCall {
			continue
		}
		if code := calls[spans[i].Metadata.Turn-1].ErrorCode; code != "" {
			spans[i].Metadata.ErrorCode, spans[i].Metadata.FinishReason = code, ""
		}
	}
	return spans
}
