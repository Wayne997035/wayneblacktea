package main

import (
	"fmt"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/scheduler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
)

// registerAttentionRoutes mounts the mute routes behind the api group's auth;
// the two writes go through mutationRL. [F1224-482]
func registerAttentionRoutes(api *echo.Group, h *handler.AttentionHandler, mutationRL echo.MiddlewareFunc) {
	api.GET("/attention/mutes", h.List)
	api.POST("/attention/mutes", h.Put, mutationRL)
	api.DELETE("/attention/mutes/:key", h.Delete, mutationRL)
}

// wireNotices returns a copy of svc with the reminder sources set, for
// GET /api/today. svc itself is left alone: get_progress keeps it, does not
// print a notice and has two seconds for everything. [F1224-483]
func wireNotices(svc *today.Service, stores storage.ServerStores) *today.Service {
	noticed := *svc
	// Not stores.GTD(): its interface has no LatestActionAt.
	noticed.SetNoticeSources(stores.AttentionMute(), buildActivityStore(stores))
	return &noticed
}

// registerNoticeJobs records failed watched jobs in the activity log, gives the
// morning message its source and deletes mutes 30 days after they ended.
// [F1224-484] [F1224-683]
func registerNoticeJobs(sched *scheduler.Scheduler, stores storage.ServerStores) error {
	sched.SetFailureRecorder(stores.GTD())
	sched.SetMorningSource(wireNotices(today.New(stores.GTD(), stores.Proposal()), stores))
	if err := sched.WithPruner(scheduler.PrunerSpec{
		Name:      "attention_mute",
		Store:     stores.AttentionMute(),
		Retention: 30 * 24 * time.Hour,
		Hour:      5,
		Minute:    30,
	}); err != nil {
		return fmt.Errorf("wiring attention_mute pruner: %w", err)
	}
	return nil
}
