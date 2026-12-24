package runtime

import (
	"fmt"

	"github.com/Wayne997035/wayneblacktea/v2/internal/trace"
	"github.com/google/uuid"
)

// Values of trace.Metadata.Status for context_compile and model_call spans.
const (
	spanStatusOK    = "ok"
	spanStatusError = "error"
)

// buildSpans turns a finished run into its trace: trigger, context_compile
// (only when a compile ran), one model_call per Generate call, each followed by
// the capability spans of its turn, result, with Sequence counting from 0. Pure apart from new span ids.
//
// Conversation text (objective, history, model output, reasoning, context
// pack, error messages) never goes into Summary or Metadata; it appears only
// as trace.DigestText. Nothing is redacted or clipped here: InsertSpans runs
// trace.Prepare, which covers every string field of a span. [F1223-43]
// [F1223-46] [F1223-71]
func buildSpans(p RunParams, run Run, calls []callRecord) []trace.Span {
	spans := make([]trace.Span, 0, len(calls)+len(run.Capabilities)+3)
	add := func(s trace.Span) {
		s.ID, s.RunID, s.Sequence = uuid.New(), run.ID, len(spans)
		spans = append(spans, s)
	}

	add(trace.Span{
		Type: trace.SpanTrigger, StartedAt: run.StartedAt, FinishedAt: run.StartedAt,
		InputDigest: trace.DigestText(p.Objective),
		Summary:     fmt.Sprintf("trigger %s ref=%s", run.Trigger.Type, run.Trigger.Ref),
		Metadata: trace.Metadata{
			TriggerType: run.Trigger.Type, TriggerRef: run.Trigger.Ref,
			PrincipalKind: run.Principal.Kind, // Principal.ID is deliberately left out
		},
	})

	if !run.ContextCompiledAt.IsZero() {
		status := spanStatusOK
		if run.FinishReason == FinishReasonContextCompilerUnavailable {
			status = spanStatusError
		}
		add(trace.Span{
			Type: trace.SpanContextCompile, StartedAt: run.StartedAt, FinishedAt: run.ContextCompiledAt,
			Summary:  "context compile " + status,
			Metadata: trace.Metadata{Status: status},
		})
	}

	for i, c := range calls {
		add(modelCallSpan(i+1, run, c))
		for _, r := range run.Capabilities { // [F1224-231]
			if r.Turn == i+1 {
				add(capabilitySpan(r))
			}
		}
	}

	finished := run.StartedAt
	if run.FinishedAt != nil {
		finished = *run.FinishedAt
	}
	add(trace.Span{
		Type: trace.SpanResult, StartedAt: finished, FinishedAt: finished,
		OutputDigest: trace.DigestText(run.FinalOutput),
		Summary:      fmt.Sprintf("result %s finish=%s", run.Status, run.FinishReason),
		Metadata: trace.Metadata{
			Status: string(run.Status), FinishReason: string(run.FinishReason), ErrorCode: run.ErrorCode,
		},
	})
	return spans
}

// modelCallSpan is the span of the turn-th Generate call. A failed call ends
// the run, so its finish reason and error code are the run's. [F1223-45]
func modelCallSpan(turn int, run Run, c callRecord) trace.Span {
	status, reason, errorCode, output := spanStatusOK, c.finishReason, "", c.output
	if !c.ok {
		status, reason, errorCode, output = spanStatusError, run.FinishReason, run.ErrorCode, ""
	}
	return trace.Span{
		Type: trace.SpanModelCall, StartedAt: c.started, FinishedAt: c.finished,
		OutputDigest: trace.DigestText(output),
		Summary: fmt.Sprintf("model call %d %s provider=%s model=%s finish=%s",
			turn, status, c.provider, c.model, reason),
		Metadata: trace.Metadata{
			Status: status, Turn: turn, Provider: c.provider, Model: c.model,
			FinishReason: string(reason), ErrorCode: errorCode,
			InputTokens: c.usage.InputTokens, OutputTokens: c.usage.OutputTokens,
			CostMicroUSD: c.usage.CostMicroUSD,
		},
	}
}

// capabilitySpan is the span of one Gateway outcome. Arguments and evidence
// appear only as digests. [F1224-231]
func capabilitySpan(r CapabilityRecord) trace.Span {
	o := r.Outcome
	return trace.Span{
		Type: trace.SpanCapability, StartedAt: o.StartedAt, FinishedAt: o.FinishedAt,
		InputDigest:  trace.DigestText(o.NormalizedArgs),
		OutputDigest: trace.DigestText(o.Evidence),
		Summary:      fmt.Sprintf("capability %s %s", o.Capability, o.Status),
		Metadata: trace.Metadata{
			Capability: o.Capability, Status: string(o.Status), ErrorCode: o.ErrorCode, Turn: r.Turn,
		},
	}
}
