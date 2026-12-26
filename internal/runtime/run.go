package runtime

import (
	"time"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/contextpack"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v2/internal/perception"
)

// Trigger records what started a run. Type is one of "user_intent",
// "operator", "event" or "deep_analysis_delegation".
type Trigger struct {
	Type string
	Ref  string
}

// Principal mirrors the principal_kind / principal_id columns.
type Principal struct {
	Kind string
	ID   string
}

// Status is the lifecycle state of a Run.
type Status string

const (
	StatusRunning   Status = "running"
	StatusCompleted Status = "completed"
	StatusFailed    Status = "failed"
)

// Turn is one model call inside a Run.
type Turn struct {
	ID            uuid.UUID
	RunID         uuid.UUID
	Sequence      int
	ModelProvider string
	ModelID       string
	InputDigest   string
	OutputDigest  string
	StartedAt     time.Time
	FinishedAt    *time.Time
	FinishReason  FinishReason
}

// Run is one runtime run. FinalOutput, HadCapabilityWrite and Capabilities are
// in-memory only (not runtime_runs columns): FinalOutput is the last answer text,
// HadCapabilityWrite is the OR of every turn's flag (seam for slice 3f).
type Run struct {
	ID                uuid.UUID
	WorkspaceID       *uuid.UUID
	Trigger           Trigger
	Principal         Principal
	PresenceSessionID *uuid.UUID
	WorkSessionID     *uuid.UUID
	OperatorID        *uuid.UUID
	Status            Status
	Budget            Budget
	ContextDigest     string // evidence of what the model saw; NEVER compare it across runs (digestItems, PR217 R1-M2)
	StartedAt         time.Time
	// ContextCompiledAt is when the context compile returned, successful or
	// not; zero when no compile ran. In memory only, like FinalOutput: it
	// times the context_compile trace span. [F1223-45]
	ContextCompiledAt  time.Time
	FinishedAt         *time.Time
	FinishReason       FinishReason
	ErrorCode          string
	Turns              []Turn
	FinalOutput        string
	HadCapabilityWrite bool
	// Capabilities are the Gateway outcomes of the run, in call order; they
	// become the capability trace spans. [F1224-231]
	Capabilities []CapabilityRecord
	// Perception is the fields of the last reply about a picture, nil without
	// one. In memory only, like FinalOutput. [F1224-582]
	Perception *perception.Report
}

// RunParams is the input to RunLoop. RepoName and WorkspaceID select the
// active work session RunLoop looks up when it attaches Run.WorkSessionID.
type RunParams struct {
	WorkspaceID       *uuid.UUID
	Trigger           Trigger
	Principal         Principal
	Budget            Budget
	PresenceSessionID *uuid.UUID
	RepoName          string
	// Objective, ProjectID, TaskID, BranchName and FilesTouched feed the
	// context pack RunLoop compiles for the run (contextpack.Request carries
	// the same names). All are optional. [F1127-52]
	Objective    string
	ProjectID    *uuid.UUID
	TaskID       *uuid.UUID
	BranchName   string
	FilesTouched []string
	// History is prior conversation messages, oldest first. RunLoop
	// normalises it (normalizeHistory) and hands it to every call. [F1209-16]
	History []ChatMessage
	// ContextProfile selects how much context is compiled; the zero value is
	// the full pack. A deep analysis run is full whatever this says.
	// [F1224-557]
	ContextProfile contextpack.Profile
	// Image is the picture attached to the current message, nil for none. It
	// is sent with every call, only to a provider that reads pictures
	// [F1224-538], and the whole run offers no tools [F1224-539].
	Image *llm.Image
}

// triggerDeepAnalysis is the Trigger.Type that always compiles the full
// context. [F1224-557]
const triggerDeepAnalysis = "deep_analysis_delegation"
