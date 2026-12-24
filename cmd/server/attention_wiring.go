package main

import (
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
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

// wireNotices returns the service GET /api/today reads.
func wireNotices(svc *today.Service, _ storage.ServerStores) *today.Service {
	return svc
}
