package mcp

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

// [F1224-656] A panicking tool fails that one call: the caller gets a fixed
// sentence with a ref, the log gets the panic value and the stack.
func TestMCPServer_ToolPanicBecomesError(t *testing.T) {
	// Not parallel: swaps slog.Default() for a capture logger.
	const sentinel = "SENTINEL-PANIC-VALUE"
	srv, ms := newTestMCPServer(t)
	ms.AddTool(mcp.NewTool("panic_probe"), func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		panic(sentinel)
	})
	buf := bufferLogger(t)

	isErr, text, err := scenRawCall(ms, scenRPC("panic_probe", `{}`))
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if !isErr || !regexp.MustCompile(`^running panic_probe failed \(ref [0-9a-f]{8}\)$`).MatchString(text) {
		t.Errorf("isError=%v text=%q, want the generic failure with a ref", isErr, text)
	}
	for _, want := range []string{sentinel, "middleware_recover_test.go"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log is missing %q: %s", want, buf.String())
		}
	}

	// A panic in a middleware itself is caught too: the recovery is outermost.
	srv.watchdog = nil
	isErr, text, err = scenRawCall(srv.MCPServer(), scenRPC("initial_instructions", `{}`))
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if !isErr || !strings.HasPrefix(text, "running initial_instructions failed") {
		t.Errorf("isError=%v text=%q, want the generic failure", isErr, text)
	}
}
