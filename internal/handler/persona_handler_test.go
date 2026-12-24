package handler_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	migrationfs "github.com/Wayne997035/wayneblacktea/v2/migrations"
)

// personaProbe wraps a store, counting writes and recording the deadlines the
// handler passes on.
type personaProbe struct {
	inner             runtime.PersonaStore
	writes            int
	readErr, writeErr error
	deadlines         []time.Duration // time left; -1 when there was no deadline
}

func (p *personaProbe) note(ctx context.Context) {
	left := time.Duration(-1)
	if d, ok := ctx.Deadline(); ok {
		left = time.Until(d)
	}
	p.deadlines = append(p.deadlines, left)
}

func (p *personaProbe) GetPersona(ctx context.Context) (runtime.PersonaSettings, error) {
	p.note(ctx)
	if p.readErr != nil {
		return runtime.PersonaSettings{}, p.readErr
	}
	return p.inner.GetPersona(ctx)
}

func (p *personaProbe) UpsertPersona(ctx context.Context, s runtime.PersonaSettings) error {
	p.note(ctx)
	p.writes++
	if p.writeErr != nil {
		return p.writeErr
	}
	return p.inner.UpsertPersona(ctx, s)
}

func personaSQLite(t *testing.T) runtime.PersonaStore {
	t.Helper()
	d, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "persona.db"), "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return sqlite.NewPersonaStore(d, nil)
}

func personaPostgres(t *testing.T) runtime.PersonaStore {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "postgres:16-alpine", tcpostgres.BasicWaitStrategies())
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("dsn: %v", err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	body, err := migrationfs.FS.ReadFile("000097_interaction_profiles.up.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return runtime.NewPGPersonaStore(pool, nil)
}

func servePersona(store runtime.PersonaStore, method, body string) *httptest.ResponseRecorder {
	e := echo.New()
	h := handler.NewPersonaHandler(store)
	e.GET("/api/control/persona", h.Get)
	e.PUT("/api/control/persona", h.Put)
	req := httptest.NewRequestWithContext(context.Background(), method, "/api/control/persona",
		strings.NewReader(body))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

const (
	personaDefaultJSON = `{"directness":0.85,"humor":0.25,"verbosity":"adaptive","initiative":0.65,` +
		`"challenge_level":0.7,"context_mode":"execution"}`
	personaCustomJSON = `{"directness":0.333,"humor":1,"verbosity":"minimal","initiative":0,` +
		`"challenge_level":0.4,"context_mode":"incident"}`
)

func wantBody(t *testing.T, rec *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if rec.Code != status || strings.TrimSpace(rec.Body.String()) != body {
		t.Errorf("got %d %s, want %d %s", rec.Code, rec.Body.String(), status, body)
	}
}

// [F1224-375] What is written is what is read, on both backends, and the store
// is called with at most five seconds.
func TestPersonaHandler_PutThenGet(t *testing.T) {
	for name, open := range map[string]func(*testing.T) runtime.PersonaStore{
		"sqlite": personaSQLite, "postgres": personaPostgres,
	} {
		t.Run(name, func(t *testing.T) {
			p := &personaProbe{inner: open(t)}
			wantBody(t, servePersona(p, http.MethodGet, ""), http.StatusOK, personaDefaultJSON)
			wantBody(t, servePersona(p, http.MethodPut, personaCustomJSON), http.StatusOK, personaCustomJSON)
			wantBody(t, servePersona(p, http.MethodGet, ""), http.StatusOK, personaCustomJSON)
			if len(p.deadlines) != 3 {
				t.Fatalf("store calls = %d, want 3", len(p.deadlines))
			}
			for i, left := range p.deadlines {
				if left <= 0 || left > 5*time.Second {
					t.Errorf("call %d: time left %v, want a deadline of at most 5s", i, left)
				}
			}
		})
	}
}

// personaWith is the valid custom body with one key changed; raw "" drops it.
func personaWith(t *testing.T, key, raw string) string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(personaCustomJSON), &m); err != nil {
		t.Fatal(err)
	}
	delete(m, key)
	if raw != "" {
		m[key] = json.RawMessage(raw)
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

const (
	errBody    = `{"error":"invalid request body"}`
	errField   = `{"error":"unknown field"}`
	errMissing = `{"error":"all of directness, humor, verbosity, initiative, challenge_level, ` +
		`context_mode are required"}`
	errRange = `{"error":"directness, humor, initiative and challenge_level must be numbers between 0 and 1"}`
	errVerb  = `{"error":"verbosity must be one of minimal, adaptive, detailed"}`
	errMode  = `{"error":"context_mode must be one of incident, exploration, execution"}`
)

// [F1224-375] Six fields and no more: a fixed rule cannot be sent in.
func TestControlHandler_PersonaUpdate_RejectsFixedInvariantFields(t *testing.T) {
	cases := map[string]struct{ body, want string }{
		"invariant key": {personaWith(t, "truthfulness", "false"), errField},
		"missing field": {personaWith(t, "humor", ""), errMissing},
		"null field":    {personaWith(t, "humor", "null"), errMissing},
		"below range":   {personaWith(t, "humor", "-1"), errRange},
		"capitalised":   {strings.Replace(personaCustomJSON, `"humor"`, `"Humor"`, 1), errField},
		"both cases": {
			strings.Replace(personaCustomJSON, `"humor":1`, `"humor":1,"Humor":1`, 1), errField,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := &personaProbe{inner: personaSQLite(t)}
			wantBody(t, servePersona(p, http.MethodPut, tc.body), http.StatusBadRequest, tc.want)
			if p.writes != 0 {
				t.Errorf("writes = %d, want 0", p.writes)
			}
		})
	}
}

// [F1224-375] Every failure has one constant answer, echoes nothing and writes
// nothing.
func TestPersonaHandler_BadValues_ConstantErrors(t *testing.T) {
	const marker = "zzmarker"
	const tooLarge = `{"error":"request body too large"}`
	padded := func(n int) string { return personaCustomJSON + strings.Repeat(" ", n-len(personaCustomJSON)) }
	cases := map[string]struct {
		body   string
		status int
		want   string
	}{
		"empty":           {"", 400, errBody},
		"not json":        {marker, 400, errBody},
		"array":           {`["` + marker + `"]`, 400, errBody},
		"string":          {`"` + marker + `"`, 400, errBody},
		"null body":       {`null`, 400, errBody},
		"number type":     {personaWith(t, "humor", `"`+marker+`"`), 400, errBody},
		"string type":     {personaWith(t, "verbosity", `7`), 400, errBody},
		"mode type":       {personaWith(t, "context_mode", `true`), 400, errBody},
		"huge number":     {personaWith(t, "humor", `1e400`), 400, errBody},
		"trailing object": {personaCustomJSON + `{}`, 400, errBody},
		"trailing text":   {personaCustomJSON + marker, 400, errBody},
		"unknown key":     {personaWith(t, marker, `1`), 400, errField},
		"above range":     {personaWith(t, "directness", `1.01`), 400, errRange},
		"initiative":      {personaWith(t, "initiative", `2`), 400, errRange},
		"challenge":       {personaWith(t, "challenge_level", `-0.5`), 400, errRange},
		"verbosity":       {personaWith(t, "verbosity", `"`+marker+`"`), 400, errVerb},
		"verbosity case":  {personaWith(t, "verbosity", `"Minimal"`), 400, errVerb},
		"verbosity space": {personaWith(t, "verbosity", `" minimal"`), 400, errVerb},
		"mode":            {personaWith(t, "context_mode", `"`+marker+`"`), 400, errMode},
		"1025 bytes":      {padded(1025), 413, tooLarge},
		"long value":      {personaWith(t, "verbosity", `"`+strings.Repeat("a", 2000)+`"`), 413, tooLarge},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := &personaProbe{inner: personaSQLite(t)}
			rec := servePersona(p, http.MethodPut, tc.body)
			wantBody(t, rec, tc.status, tc.want)
			if p.writes != 0 || strings.Contains(rec.Body.String(), marker) {
				t.Errorf("writes = %d body = %s", p.writes, rec.Body.String())
			}
		})
	}
	t.Run("1024 bytes is accepted", func(t *testing.T) {
		wantBody(t, servePersona(personaSQLite(t), http.MethodPut, padded(1024)), 200, personaCustomJSON)
	})
	t.Run("store errors", func(t *testing.T) {
		const internal = `{"error":"internal server error"}`
		boom := errors.New(marker)
		p := &personaProbe{inner: personaSQLite(t), readErr: boom, writeErr: boom}
		wantBody(t, servePersona(p, http.MethodGet, ""), 500, internal)
		wantBody(t, servePersona(p, http.MethodPut, personaCustomJSON), 500, internal)
		p.readErr = nil
		wantBody(t, servePersona(p, http.MethodGet, ""), 200, personaDefaultJSON)
	})
}
