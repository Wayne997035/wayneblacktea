package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/aicost"
	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/operator"
	"github.com/Wayne997035/wayneblacktea/v2/internal/scheduler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
)

// operatorSyncTimeout bounds writing the manifests and states at startup.
const operatorSyncTimeout = 10 * time.Second

// newOperatorService builds the standing operators over the backend in use.
// Without CLAUDE_API_KEY they have no missions and say they are not configured.
// A nil now means time.Now. A failed first Sync is only logged: every tick and
// every request tries it again. [F1224-604] [F1224-606] [F1224-608]
func newOperatorService(stores storage.ServerStores, aiw aiWiring, now func() time.Time) *operator.Service {
	workspaceID := stores.WorkspaceID()
	var store operator.Store
	var actions capability.ActionStore
	if pool := stores.PgxPool(); pool != nil {
		store = operator.NewPGStore(pool, workspaceID)
		actions = capability.NewPGActionStore(pool)
	} else {
		store = wbtsqlite.NewOperatorStore(stores.SqliteDB(), workspaceID)
		actions = wbtsqlite.NewRuntimeActionStore(stores.SqliteDB())
	}
	deps := scheduler.OperatorMissionDeps{
		GTD:         stores.GTD(),
		Decision:    stores.Decision(),
		Knowledge:   stores.Knowledge(),
		Playbook:    stores.Playbook(),
		Proposal:    stores.Proposal(),
		Runs:        newRunStore(stores),
		Actions:     actions,
		Ledger:      aiw.costRecorder,
		WorkspaceID: workspaceID,
	}
	if key := os.Getenv("CLAUDE_API_KEY"); key != "" {
		deps.NewReflector = func(rec aicost.Recorder) ai.ReflectorIface {
			return ai.NewReflector(key).WithCostRecorder(rec, workspaceID)
		}
	}
	svc := operator.NewService(operator.Options{
		Store: store, Missions: scheduler.NewOperatorMissions(deps), Now: now,
	})
	ctx, cancel := context.WithTimeout(context.Background(), operatorSyncTimeout)
	defer cancel()
	if err := svc.Sync(ctx); err != nil {
		slog.Warn("operators: not synced yet", "error", err)
	}
	return svc
}

// registerOperatorRoutes adds the operator routes to the api group; the five
// controls are rate-limited. [F1224-605]
func registerOperatorRoutes(api *echo.Group, h *handler.OperatorHandler, mutationRL echo.MiddlewareFunc) {
	api.GET("/operators", h.List)
	api.POST("/operators/:key/pause", h.Pause, mutationRL)
	api.POST("/operators/:key/resume", h.Resume, mutationRL)
	api.POST("/operators/:key/disable", h.Disable, mutationRL)
	api.POST("/operators/:key/run", h.Run, mutationRL)
	api.POST("/operators/:key/dry-run", h.DryRun, mutationRL)
}

// registerOperatorTick ticks svc from sched; without svc there is nothing to
// tick. [F1224-604]
func registerOperatorTick(sched *scheduler.Scheduler, svc *operator.Service) error {
	if svc == nil {
		return nil
	}
	if err := sched.WithOperatorTick(svc.Tick); err != nil {
		return fmt.Errorf("operators: %w", err)
	}
	return nil
}
