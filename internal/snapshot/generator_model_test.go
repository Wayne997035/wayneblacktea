package snapshot

import (
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
)

// [F1210-02] the snapshot generator follows the single default model source.
func TestSnapshotModel_FollowsLLMDefault(t *testing.T) {
	t.Parallel()
	if snapshotModel != llm.DefaultClaudeModel {
		t.Errorf("snapshotModel = %q; want llm.DefaultClaudeModel (%q)", snapshotModel, llm.DefaultClaudeModel)
	}
}
