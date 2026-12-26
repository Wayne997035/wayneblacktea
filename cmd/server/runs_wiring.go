package main

import (
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
)

// newRunHandler serves the run history of the backend in use. [F1224-568]
func newRunHandler(stores storage.ServerStores) *handler.RunHandler {
	var store wbtruntime.RunHistoryStore
	if pool := stores.PgxPool(); pool != nil {
		store = wbtruntime.NewPGRunHistoryStore(pool, stores.WorkspaceID())
	} else {
		store = wbtsqlite.NewRunHistoryStore(stores.SqliteDB())
	}
	return handler.NewRunHandler(wbtruntime.NewRunHistory(store, nil))
}

// registerRunRoutes adds GET /api/runtime/runs to the api group. It only reads,
// so like the other reads it has no rate limit. [F1224-568]
func registerRunRoutes(api *echo.Group, h *handler.RunHandler) {
	api.GET("/runtime/runs", h.List)
}
