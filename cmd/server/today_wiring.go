package main

import (
	"context"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
)

// todaySetup lists what the user has to configure or repair, from state the
// process already holds: cands is the number of conversation providers.
// [F1224-277]
func todaySetup(
	cands int, chain func() []llm.ProviderHealth, discord func() handler.DiscordHealthState,
) func(context.Context) []today.SetupItem {
	return func(context.Context) []today.SetupItem {
		var items []today.SetupItem
		if cands == 0 { // [F1224-650] only claude and groq can chat
			items = append(items, today.SetupItem{
				ID:    "conversation_unconfigured",
				Title: "Chat is off: set a Claude or Groq key, and keep one of them in AI_FALLBACK_PROVIDERS",
			})
		}
		if allSustained(chain()) {
			items = append(items, today.SetupItem{ID: "llm_down", Title: "Every LLM provider keeps failing"})
		}
		if discord().Status == handler.DiscordStatusDegraded {
			items = append(items, today.SetupItem{ID: "discord_degraded", Title: "The Discord bot is not running"})
		}
		return items
	}
}

// allSustained is false for an empty chain: nothing has failed there.
func allSustained(providers []llm.ProviderHealth) bool {
	for _, p := range providers {
		if !p.Sustained {
			return false
		}
	}
	return len(providers) > 0
}

// registerTodayRoutes mounts GET /api/today behind the api group's auth. It
// takes the root router too, and MUST NOT register on it: that would serve the
// user's tasks without a credential. [F1224-276]
func registerTodayRoutes(_ *echo.Echo, api *echo.Group, h *handler.TodayHandler) {
	api.GET("/today", h.GetToday)
}
