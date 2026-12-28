// Package trace holds the execution trace of a runtime run: the span types, the
// redaction every span goes through before it is stored, and the Postgres
// store. The SQLite twin is in internal/storage/sqlite.
package trace

import (
	"time"

	"github.com/google/uuid"
)

// SpanType is the value of trace_spans.span_type.
type SpanType string

// The span types written by this slice.
const (
	SpanTrigger        SpanType = "trigger"
	SpanContextCompile SpanType = "context_compile"
	SpanModelCall      SpanType = "model_call"
	SpanCapability     SpanType = "capability" // [F1224-231]
	SpanResult         SpanType = "result"
)

// Metadata is the closed set of structured facts a span may carry. It is a
// fixed struct on purpose: no caller can attach arbitrary JSON, and no field is
// meant for conversation content. Stored as metadata_json. [F1223-46]
type Metadata struct {
	Status        string `json:"status,omitempty"`
	TriggerType   string `json:"trigger_type,omitempty"`
	TriggerRef    string `json:"trigger_ref,omitempty"`
	PrincipalKind string `json:"principal_kind,omitempty"`
	Provider      string `json:"provider,omitempty"`
	Model         string `json:"model,omitempty"`
	FinishReason  string `json:"finish_reason,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	Turn          int    `json:"turn,omitempty"`
	InputTokens   int    `json:"input_tokens,omitempty"`
	OutputTokens  int    `json:"output_tokens,omitempty"`
	CostMicroUSD  int64  `json:"cost_micro_usd,omitempty"`
	Capability    string `json:"capability,omitempty"` // [F1224-231]
}

// Span is one row of trace_spans. It has no raw-content field: conversation
// text appears only as InputDigest / OutputDigest (see DigestText).
type Span struct {
	ID           uuid.UUID
	RunID        uuid.UUID
	Type         SpanType
	Sequence     int
	StartedAt    time.Time
	FinishedAt   time.Time
	InputDigest  string // "sha256:<hex>" or ""
	OutputDigest string // "sha256:<hex>" or ""
	Summary      string
	Metadata     Metadata
}
