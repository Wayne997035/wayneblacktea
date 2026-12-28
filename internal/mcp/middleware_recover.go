package mcp

import (
	"context"
	"fmt"
	"runtime/debug"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// recoverMiddleware turns a panic in a tool, or in any middleware registered
// after it, into a failed result for that one call. Without it a panic ends the
// whole stdio process. [F1224-656] It MUST be registered first, so that it is
// outermost.
//
// Not server.WithRecovery(): that hands the panic value back to the caller and
// writes no log. Here the value and stack reach only the log.
func recoverMiddleware() server.ToolHandlerMiddleware {
	return func(next server.ToolHandlerFunc) server.ToolHandlerFunc {
		return func(ctx context.Context, req mcp.CallToolRequest) (res *mcp.CallToolResult, err error) {
			defer func() {
				if r := recover(); r != nil {
					// %v, never %w: a wrapped sentinel would be echoed to the caller.
					res, err = storeErrorResult("running "+req.Params.Name,
						fmt.Errorf("panic: %v\n%s", r, debug.Stack())), nil
				}
			}()
			return next(ctx, req)
		}
	}
}
