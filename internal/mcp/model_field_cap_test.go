package mcp

import (
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/contextpack"
)

// [PR217 R2-S1] [F1204-07] MCP free-text bodies and context pack fields share one cap.
// gtdBodyMaxRunes is defined as contextpack.ModelFieldMaxRunes; this pins it so
// turning it back into an independent literal and changing the number goes red.
func TestGTDBodyMaxRunes_IsContextPackModelFieldMaxRunes(t *testing.T) {
	if gtdBodyMaxRunes != contextpack.ModelFieldMaxRunes {
		t.Errorf("gtdBodyMaxRunes = %d, want contextpack.ModelFieldMaxRunes (%d)", gtdBodyMaxRunes, contextpack.ModelFieldMaxRunes)
	}
}
