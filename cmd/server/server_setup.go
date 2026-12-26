package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/labstack/echo/v4"
	echolog "github.com/labstack/echo/v4/middleware"

	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
)

// resolveServerEnv reads the env the server needs before it touches any
// backend: API key, APP_ENV inheritance, listen port and CORS origins, in that
// order. [F1224-190]
func resolveServerEnv() (apiKey, port, allowedOrigins string, err error) {
	apiKey = os.Getenv("API_KEY")
	if err := validateAPIKey(apiKey); err != nil {
		return "", "", "", err
	}
	if env := os.Getenv("RAILWAY_ENVIRONMENT"); env != "" && os.Getenv("APP_ENV") == "" {
		// Secure-by-default: Railway's RAILWAY_ENVIRONMENT is authoritative on
		// Railway-hosted deploys. Inheriting APP_ENV avoids cookie Secure flag
		// being off in production when operator forgets to set APP_ENV
		// explicitly. Set APP_ENV manually to override (e.g. staging-on-Railway).
		if err := os.Setenv("APP_ENV", env); err != nil {
			log.Printf("WARNING: failed to inherit APP_ENV from RAILWAY_ENVIRONMENT=%q: %v", env, err)
		} else {
			log.Printf("INFO: APP_ENV inherited from RAILWAY_ENVIRONMENT=%q (set APP_ENV explicitly to override)", env)
		}
	}
	port = os.Getenv("PORT")
	if port == "" {
		port = "8420"
	}
	allowedOrigins, err = resolveAllowedOrigins(port)
	if err != nil {
		return "", "", "", err
	}
	return apiKey, port, allowedOrigins, nil
}

// migrateIfPostgres runs the schema migrations for the Postgres backend and is
// a no-op for every other one. [F1224-191]
//
// Auto-migrate is the server's responsibility, not the MCP stdio client's.
// MCP stdio (`wbt mcp`) intentionally skips migration: short-lived stdio
// processes that die mid-`pg_advisory_lock` leak the migration lock and
// stall every subsequent boot. Migration runs here so the long-lived
// server owns lock acquisition + release. Set WBT_AUTO_MIGRATE=false to
// disable (e.g. CI). SQLite skips migrations (schema.sql handles it).
//
// 2-minute ceiling on lock acquisition: if Aiven is unreachable or another
// process holds the migration lock, fail-closed at startup instead of
// hanging indefinitely. golang-migrate's pgx/v5 driver honours context
// cancellation on the advisory_lock query.
func migrateIfPostgres(backend storage.Backend) error {
	if backend == storage.BackendPostgres {
		migrateCtx, migrateCancel := context.WithTimeout(context.Background(), 2*time.Minute)
		err := storage.RunMigrations(migrateCtx, os.Getenv("DATABASE_URL"))
		migrateCancel()
		if err != nil {
			return fmt.Errorf("auto-migrate: %w", err)
		}
	}
	return nil
}

// useGlobalMiddleware mounts the middleware every route gets: request log,
// panic recovery, body limit, CORS and the security headers. [F1224-192]
func useGlobalMiddleware(e *echo.Echo, allowedOrigins string) {
	e.Use(echolog.RequestLoggerWithConfig(echolog.RequestLoggerConfig{
		LogMethod: true, LogURI: true, LogStatus: true,
		LogLatency: true, LogHost: true, LogError: true,
		LogValuesFunc: func(c echo.Context, v echolog.RequestLoggerValues) error {
			if v.URI == "/health" {
				return nil
			}
			fmt.Fprintf(os.Stdout, "INFO REQUEST method=%s uri=%s status=%d latency=%s host=%s\n",
				v.Method, v.URI, v.Status, v.Latency, v.Host)
			return nil
		},
	}))
	e.Use(echolog.Recover())
	e.Use(echolog.BodyLimit("1M"))
	e.Use(apimw.CORSMiddleware(allowedOrigins))
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Response().Header().Set("Content-Security-Policy",
				"default-src 'self'; "+
					"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; "+
					"font-src 'self' https://fonts.gstatic.com; "+
					"script-src 'self'; "+
					"connect-src 'self'; "+
					"img-src 'self' data:; "+
					"frame-ancestors 'none'")
			c.Response().Header().Set("X-Frame-Options", "DENY")
			c.Response().Header().Set("X-Content-Type-Options", "nosniff")
			c.Response().Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
			if os.Getenv("APP_ENV") == "production" {
				c.Response().Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}
			return next(c)
		}
	})
}
