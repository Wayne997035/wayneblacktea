package operator

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// Errors of the controls.
var (
	ErrUnknownOperator = errors.New("operator: unknown operator")
	ErrNotConfigured   = errors.New("operator: no model key")
	ErrDisabled        = errors.New("operator: disabled")
	ErrAlreadyRunning  = errors.New("operator: already running")
	ErrDailyBudget     = errors.New("operator: daily budget spent")
)

// Record is one operator of a workspace with its state.
type Record struct {
	ID    uuid.UUID
	Key   string
	State State
}

// Store keeps the operators of one workspace. It is the dual-backend seam of
// ADR 0003: every state rule is in Go (state.go), an implementation only locks,
// reads and writes. PGStore and sqlite.OperatorStore implement it. [F1224-590]
type Store interface {
	// Sync writes one operators row per manifest and, only where it is missing,
	// the state row initial returns. One transaction.
	Sync(ctx context.Context, ms []Manifest, now time.Time, initial func(Manifest) State) error
	// List returns the operators of the workspace with their state.
	List(ctx context.Context) ([]Record, error)
	// Update locks the state row of key, lets fn change it and writes it back.
	// An error from fn is returned unwrapped and nothing is written. fn runs
	// exactly once and must not touch the database.
	Update(ctx context.Context, key string, fn func(*State) error) error
}

// RowID is the id of an operator: the same for a workspace and key on every
// start. No workspace is uuid.Nil. [F1224-590]
func RowID(workspaceID uuid.UUID, key string) uuid.UUID {
	return uuid.NewSHA1(workspaceID, []byte(key))
}
