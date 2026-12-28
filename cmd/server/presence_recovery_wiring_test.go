package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	apimw "github.com/Wayne997035/wayneblacktea/v3/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v3/internal/presence"
	presencestore "github.com/Wayne997035/wayneblacktea/v3/internal/presence/store"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage"
)

const recoveryKey = "recovery-wiring-key"

// recoveryServer mounts presence the way run() does, over a real store.
func recoveryServer(t *testing.T, stores storage.ServerStores) (*httptest.Server, *presence.Hub) {
	t.Helper()
	e := echo.New()
	api := e.Group("/api", apimw.APIKeyMiddleware(recoveryKey, stores.WebSession(), "", nil))
	hub := registerPresence(api, fakeStarter{}, "", recoveryKey, stores.WebSession(), presenceTiming{})
	hub.SetRecovery(stores.PresenceSession(), stores.WorkspaceID())
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	return srv, hub
}

func seedPresenceRow(t *testing.T, stores storage.ServerStores, age time.Duration) uuid.UUID {
	t.Helper()
	id := uuid.New()
	err := stores.PresenceSession().Upsert(context.Background(), stores.WorkspaceID(), presencestore.Record{
		ID: id, Turns: []presencestore.Turn{{User: "q", Assistant: "a"}}, UpdatedAt: time.Now().Add(-age),
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	return id
}

func presenceRowExists(t *testing.T, stores storage.ServerStores, id uuid.UUID) bool {
	t.Helper()
	_, ok, err := stores.PresenceSession().Get(context.Background(), stores.WorkspaceID(), id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	return ok
}

func postResume(t *testing.T, srv *httptest.Server, key string, id uuid.UUID) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		srv.URL+"/api/presence/sessions", strings.NewReader(`{"resume_id":"`+id.String()+`"}`))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return resp.StatusCode, string(body)
}

// [F1224-428] A resume id is no credential: without a login nothing is
// answered, with one the conversation comes back.
func TestPresenceWiring_ResumeRequiresAuth(t *testing.T) {
	stores := wiringStores(t)
	srv, _ := recoveryServer(t, stores)
	id := seedPresenceRow(t, stores, time.Hour)

	code, body := postResume(t, srv, "", id)
	if code != http.StatusUnauthorized || strings.Contains(body, id.String()) || strings.Contains(body, "resumed") {
		t.Fatalf("without credentials = %d %q, want 401", code, body)
	}
	code, body = postResume(t, srv, recoveryKey, id)
	var got struct {
		ID      uuid.UUID `json:"id"`
		Resumed bool      `json:"resumed"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || code != http.StatusCreated || got.ID != id || !got.Resumed {
		t.Fatalf("with the key = %d %q, want 201 resumed", code, body)
	}
}

// run() must hand the store over after the routes exist and before the server
// starts. [F1224-428]
func TestPresenceWiring_RecoveryStoreIsWired(t *testing.T) {
	top, calls := sourceFunc(t, "main.go", "run")
	index := func(prefix string) int {
		return slices.IndexFunc(top, func(s string) bool { return strings.HasPrefix(s, prefix) })
	}
	wired := index("hub.SetRecovery(stores.PresenceSession(), stores.WorkspaceID())")
	retry := index("hub.SetRetryStarter(")
	start := index("if err := e.Start(")
	if wired < 0 || retry < 0 || wired < retry || wired > start || calls["hub.SetRecovery"] != 1 {
		t.Fatalf("SetRecovery at %d, SetRetryStarter at %d, e.Start at %d, calls %d",
			wired, retry, start, calls["hub.SetRecovery"])
	}

	// What that call wires: a sentence for a session that is not in memory
	// lands in the row the routes read.
	stores := wiringStores(t)
	_, hub := recoveryServer(t, stores)
	id := seedPresenceRow(t, stores, time.Hour)
	hub.AppendHistory(id, "done")
	rec, ok, err := stores.PresenceSession().Get(context.Background(), stores.WorkspaceID(), id)
	if err != nil || !ok || len(rec.Turns) != 1 || !slices.Equal(rec.Turns[0].Notes, []string{"done"}) {
		t.Fatalf("row = %v %+v %v", ok, rec.Turns, err)
	}
}

// [F1224-428] Both backends run the daily job, and it deletes only rows older
// than 30 days.
func TestWireScheduler_RegistersPresenceSessionPrune(t *testing.T) {
	for name, open := range map[string]func(*testing.T) storage.ServerStores{
		"sqlite": wiringStores, "postgres": postgresWiringStores,
	} {
		t.Run(name, func(t *testing.T) {
			stores := open(t)
			old := seedPresenceRow(t, stores, 31*24*time.Hour)
			young := seedPresenceRow(t, stores, 24*time.Hour)
			runPrunerJob(t, stores, "daily-presence_session-prune", func() bool {
				return !presenceRowExists(t, stores, old)
			})
			if !presenceRowExists(t, stores, young) {
				t.Fatal("the 1 day old row was pruned")
			}
		})
	}
}
