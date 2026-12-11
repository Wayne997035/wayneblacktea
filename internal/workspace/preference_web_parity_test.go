package workspace_test

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/workspace"
)

var (
	webAllowedBlockRe = regexp.MustCompile(`(?s)ALLOWED_MODELS\s*=\s*\[(.*?)\]\s*as const`)
	webQuotedRe       = regexp.MustCompile(`'([^']+)'|"([^"]+)"`)
)

// parseWebAllowedModels returns the model strings inside the
// `ALLOWED_MODELS = [...] as const` block of a TypeScript source, or nil when
// the block is absent.
func parseWebAllowedModels(src string) []string {
	m := webAllowedBlockRe.FindStringSubmatch(src)
	if m == nil {
		return nil
	}
	var out []string
	for _, q := range webQuotedRe.FindAllStringSubmatch(m[1], -1) {
		if q[1] != "" {
			out = append(out, q[1])
		} else {
			out = append(out, q[2])
		}
	}
	sort.Strings(out)
	return out
}

// [F1210-03] the server allow-list and the web selector list must be the same
// set; a model on only one side is either unselectable or silently rejected.
func TestAllowedModels_MatchWebList(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "web", "src", "types", "api.ts")
	raw, err := os.ReadFile(path) //nolint:gosec // G304: fixed repo-relative path, test only
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	web := parseWebAllowedModels(string(raw))
	if len(web) == 0 {
		t.Fatalf("parsed 0 models from %s; parser or file layout is broken", path)
	}
	webSet := make(map[string]struct{}, len(web))
	for _, m := range web {
		webSet[m] = struct{}{}
	}
	if _, ok := webSet["claude-haiku-5-5"]; !ok {
		t.Errorf("web list %v does not contain claude-haiku-5-5", web)
	}
	for m := range workspace.AllowedModels {
		if _, ok := webSet[m]; !ok {
			t.Errorf("server model %q missing from web ALLOWED_MODELS", m)
		}
	}
	for m := range webSet {
		if !workspace.IsAllowedModel(m) {
			t.Errorf("web model %q missing from workspace.AllowedModels", m)
		}
	}
}

// The parser must find nothing in text without the block, so the parity test
// above cannot pass vacuously.
func TestParseWebAllowedModels_EmptyOnMissingBlock(t *testing.T) {
	t.Parallel()
	if got := parseWebAllowedModels("export const OTHER = ['a'] as const"); len(got) != 0 {
		t.Errorf("parsed %v from text without ALLOWED_MODELS", got)
	}
	if got := parseWebAllowedModels("export const ALLOWED_MODELS = ['x', \"y\"] as const"); len(got) != 2 {
		t.Errorf("parsed %v; want 2 models", got)
	}
}
