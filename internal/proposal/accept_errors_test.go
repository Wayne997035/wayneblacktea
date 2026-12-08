package proposal

import (
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
)

// TestOpError guards [F1208-120]: text parity with the former fmt.Errorf,
// nil-Err safety, and Is/As traversal through Unwrap (including the
// value-typed knowledge.ErrDuplicate).
func TestOpError(t *testing.T) {
	t.Run("error text joins op and cause", func(t *testing.T) {
		e := &OpError{Op: "x", Err: io.EOF}
		if got, want := e.Error(), "x: EOF"; got != want {
			t.Errorf("Error() = %q, want %q", got, want)
		}
		if !errors.Is(e, io.EOF) {
			t.Error("errors.Is(e, io.EOF) = false, want true")
		}
	})

	t.Run("nil Err returns Op without panic", func(t *testing.T) {
		e := &OpError{Op: "creating goal"}
		if got, want := e.Error(), "creating goal"; got != want {
			t.Errorf("Error() = %q, want %q", got, want)
		}
		if e.Unwrap() != nil {
			t.Errorf("Unwrap() = %v, want nil", e.Unwrap())
		}
	})

	t.Run("empty Op keeps colon form", func(t *testing.T) {
		e := &OpError{Err: io.EOF}
		if got, want := e.Error(), ": EOF"; got != want {
			t.Errorf("Error() = %q, want %q", got, want)
		}
	})

	t.Run("wrapping value-typed ErrDuplicate still matches errors.As", func(t *testing.T) {
		var err error = &OpError{Op: "creating knowledge item", Err: knowledge.ErrDuplicate{}}
		var dup knowledge.ErrDuplicate
		if !errors.As(err, &dup) {
			t.Error("errors.As(err, *knowledge.ErrDuplicate) = false, want true")
		}
		var opErr *OpError
		if !errors.As(err, &opErr) || opErr.Op != "creating knowledge item" {
			t.Errorf("errors.As(err, **OpError) = %v op=%v", errors.As(err, &opErr), opErr)
		}
	})

	t.Run("wrapping gtd.ErrConflict still matches errors.Is", func(t *testing.T) {
		err := fmt.Errorf("outer: %w", &OpError{Op: "creating project", Err: gtd.ErrConflict})
		if !errors.Is(err, gtd.ErrConflict) {
			t.Error("errors.Is(err, gtd.ErrConflict) = false, want true")
		}
		var opErr *OpError
		if !errors.As(err, &opErr) || opErr.Op != "creating project" {
			t.Errorf("errors.As(err, **OpError) failed, got %v", opErr)
		}
	})
}
