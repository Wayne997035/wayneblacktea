package capability

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v2/internal/risk"
	"github.com/google/uuid"
)

const createTaskName = "create_task"

const createTaskDescription = "Propose creating one task. Nothing is created until the user approves on screen. " +
	"due_date is optional and must be YYYY-MM-DD; resolve relative dates using the dates listed in the system " +
	"prompt, and omit it if the user gave no date."

const createTaskSchema = `{"type":"object","properties":{` +
	`"title":{"type":"string","minLength":1,"maxLength":200},` +
	`"description":{"type":"string","maxLength":2000},` +
	`"due_date":{"type":"string","description":"YYYY-MM-DD"}},` +
	`"required":["title"],"additionalProperties":false}`

var (
	errCreateTaskArgs = errors.New("create_task: invalid arguments")
	errApprovalOnly   = errors.New("create_task: runs only through an approval")
)

var _ Approvable = createTask{}

type createTask struct {
	now func() time.Time
}

// NewCreateTask registers create_task, a task the user must approve before it
// exists. now decides what "today" is; nil means time.Now.
func NewCreateTask(now func() time.Time) Registration {
	if now == nil {
		now = time.Now
	}
	c := createTask{now: now}
	return Registration{
		Capability:  c,
		Description: createTaskDescription,
		InputSchema: json.RawMessage(createTaskSchema),
		Normalize:   c.normalize,
	}
}

func (createTask) Spec() Spec {
	return Spec{
		Name:             createTaskName,
		Version:          "1",
		EffectClass:      policy.EffectWriteReversible,
		RiskTier:         risk.T3,
		Timeout:          5 * time.Second,
		Idempotency:      IdempotencyNone,
		VerificationMode: VerificationNone,
	}
}

// Execute always fails: the only way to create the task is Apply.
func (createTask) Execute(context.Context, Request) (Result, error) {
	return Result{}, errApprovalOnly
}

func (c createTask) normalize(json.RawMessage) (json.RawMessage, error) {
	return nil, errCreateTaskArgs
}

// Canonical implements Approvable.
func (createTask) Canonical(json.RawMessage) (json.RawMessage, error) {
	return nil, errCreateTaskArgs
}

// Apply implements Approvable.
func (createTask) Apply(context.Context, TxWriter, Request) (uuid.UUID, error) {
	return uuid.Nil, ErrApprovalUnavailable
}
