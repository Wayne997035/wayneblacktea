// [F1123-30] tests moved unchanged from internal/runtime; assertions are verbatim.

package bootcfg_test

import (
	"errors"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/bootcfg"
)

func TestWorkspaceIDFromEnv_Unset(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "")
	got, err := bootcfg.WorkspaceIDFromEnv()
	if err != nil {
		t.Fatalf("WorkspaceIDFromEnv: %v", err)
	}
	if got != nil {
		t.Errorf("expected nil workspace when env unset, got %v", got)
	}
}

func TestWorkspaceIDFromEnv_Valid(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "550e8400-e29b-41d4-a716-446655440000")
	got, err := bootcfg.WorkspaceIDFromEnv()
	if err != nil {
		t.Fatalf("WorkspaceIDFromEnv: %v", err)
	}
	if got == nil {
		t.Fatal("expected non-nil workspace id")
	}
	if got.String() != "550e8400-e29b-41d4-a716-446655440000" {
		t.Errorf("got %s, want 550e8400-...", got.String())
	}
}

func TestWorkspaceIDFromEnv_Invalid(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "not-a-uuid")
	_, err := bootcfg.WorkspaceIDFromEnv()
	if !errors.Is(err, bootcfg.ErrInvalidWorkspaceID) {
		t.Errorf("expected ErrInvalidWorkspaceID, got %v", err)
	}
}

func TestWorkspaceIDFromEnv_Sentinel(t *testing.T) {
	// migration 000015 placeholder UUID — server MUST refuse to start.
	t.Setenv("WORKSPACE_ID", "00000000-0000-0000-0000-000000000001")
	_, err := bootcfg.WorkspaceIDFromEnv()
	if !errors.Is(err, bootcfg.ErrSentinelWorkspaceID) {
		t.Errorf("expected ErrSentinelWorkspaceID, got %v", err)
	}
}

func TestWorkspaceIDFromEnv_TrimsWhitespace(t *testing.T) {
	t.Setenv("WORKSPACE_ID", "  550e8400-e29b-41d4-a716-446655440000  ")
	got, err := bootcfg.WorkspaceIDFromEnv()
	if err != nil {
		t.Fatalf("WorkspaceIDFromEnv: %v", err)
	}
	if got == nil || got.String() != "550e8400-e29b-41d4-a716-446655440000" {
		t.Errorf("expected trimmed UUID, got %v", got)
	}
}
