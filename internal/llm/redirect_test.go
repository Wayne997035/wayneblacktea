package llm

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/option"
)

// [F1224-787] What the user says goes to the provider and nowhere else, whatever the
// provider answers.
func TestChatProviders_RefuseRedirects(t *testing.T) {
	for _, status := range []int{301, 302, 307, 308} {
		for _, provider := range []string{claudeProviderName, provGroq} {
			t.Run(provider+" "+strconv.Itoa(status), func(t *testing.T) {
				var asked, elsewhere atomic.Int32
				other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
				defer other.Close()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					asked.Add(1)
					http.Redirect(w, r, other.URL, status)
				}))
				defer srv.Close()

				var client JSONClient
				if provider == provGroq {
					g, err := NewGroqClient(GroqConfig{APIKey: "k"})
					if err != nil {
						t.Fatalf("NewGroqClient: %v", err)
					}
					g.setEndpoint(srv.URL)
					client = g
				} else {
					cfg := ClaudeConfig{APIKey: "k", DisableRetries: true}
					client = newClaudeClientOpts(cfg, DefaultClaudeModel, option.WithBaseURL(srv.URL))
				}
				if _, err := client.CompleteJSON(context.Background(), JSONRequest{User: "hi", MaxTokens: 16}); err == nil {
					t.Error("err = nil, want the redirect to count as a failure")
				}
				if asked.Load() == 0 || elsewhere.Load() != 0 {
					t.Errorf("provider got %d requests and the redirect target %d, want some and none", asked.Load(), elsewhere.Load())
				}
			})
		}
	}
}

// [F1224-787] The test above gives the Groq client an address of this machine, and with
// it another transport. This is the client as it is used, sent to a public host.
func TestNewGroqClient_RefusesRedirects(t *testing.T) {
	c, err := NewGroqClient(GroqConfig{APIKey: "k"})
	if err != nil {
		t.Fatalf("NewGroqClient: %v", err)
	}
	next := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "https://93.184.216.34/", nil)
	if err := c.http.CheckRedirect(next, nil); !errors.Is(err, errRedirect) {
		t.Errorf("CheckRedirect = %v, want %v", err, errRedirect)
	}
}

// [F1224-787] The clients that other packages build for themselves.
func TestAnthropicClients_AllRefuseRedirects(t *testing.T) {
	const call = "anthropic.NewClient("
	found := 0
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
			if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path) //nolint:gosec // G304: a file of this repository
			if err != nil {
				return err
			}
			for line := range strings.Lines(string(src)) {
				if !strings.Contains(line, call) || strings.HasPrefix(strings.TrimSpace(line), "//") {
					continue
				}
				found++
				inherits := filepath.Base(path) == "claude.go" // newClaudeClientOpts, tested above
				if !inherits && !strings.Contains(line, "llm.AnthropicNoRedirect()") {
					t.Errorf("%s follows redirects: %s", path, strings.TrimSpace(line))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	if found < 7 {
		t.Errorf("found %d clients, want at least the 7 of 3.0", found)
	}
}
