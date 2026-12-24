package handler_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
)

// attentionProbe is a mute store in memory. It counts the calls and records the
// deadlines and arguments the handler passes on.
type attentionProbe struct {
	rows                    map[string]today.Mute
	lists, puts, deletes    int
	listErr, putErr, delErr error
	deadlines               []time.Duration // time left; -1 when there was no deadline
	lastUntil               *time.Time
	lastNow                 time.Time
	lastDeleted             string
}

func newAttentionProbe() *attentionProbe { return &attentionProbe{rows: map[string]today.Mute{}} }

func (p *attentionProbe) note(ctx context.Context) {
	left := time.Duration(-1)
	if d, ok := ctx.Deadline(); ok {
		left = time.Until(d)
	}
	p.deadlines = append(p.deadlines, left)
}

func (p *attentionProbe) ListMutes(ctx context.Context) ([]today.Mute, error) {
	p.note(ctx)
	p.lists++
	if p.listErr != nil {
		return nil, p.listErr
	}
	var out []today.Mute
	for _, key := range slices.Sorted(maps.Keys(p.rows)) {
		out = append(out, p.rows[key])
	}
	return out, nil
}

func (p *attentionProbe) PutMute(ctx context.Context, key string, until *time.Time, now time.Time) error {
	p.note(ctx)
	p.puts++
	p.lastUntil, p.lastNow = until, now
	if p.putErr != nil {
		return p.putErr
	}
	p.rows[key] = today.Mute{Key: key, Until: until, CreatedAt: now}
	return nil
}

func (p *attentionProbe) DeleteMute(ctx context.Context, key string) error {
	p.note(ctx)
	p.deletes++
	p.lastDeleted = key
	if p.delErr != nil {
		return p.delErr
	}
	delete(p.rows, key)
	return nil
}

func (p *attentionProbe) PruneOlderThan(context.Context, time.Time) (int64, error) { return 0, nil }

const attentionPath = "/api/attention/mutes"

// attentionNow is Thursday noon in Taipei.
var attentionNow = time.Date(2026, 12, 24, 4, 0, 0, 0, time.UTC)

func fixedClock(at time.Time) func() time.Time { return func() time.Time { return at } }

// serveAttention goes through the router, so the path parameter arrives as it
// does in the server.
func serveAttention(
	store today.MuteStore, now func() time.Time, method, path, body string,
) *httptest.ResponseRecorder {
	e := echo.New()
	h := handler.NewAttentionHandler(store, now)
	e.GET(attentionPath, h.List)
	e.POST(attentionPath, h.Put)
	e.DELETE(attentionPath+"/:key", h.Delete)
	req := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func muteBody(t *testing.T, key, mode string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"key": key, "mode": mode})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// deletePath encodes the colon as the browser's encodeURIComponent does;
// url.PathEscape would leave it.
func deletePath(key string) string { return attentionPath + "/" + url.QueryEscape(key) }

// [F1224-480] A mute shows in the list until it is deleted, and deleting twice
// is fine.
func TestAttentionHandler_PutListDelete(t *testing.T) {
	p := newAttentionProbe()
	serve := func(method, path, body string) *httptest.ResponseRecorder {
		return serveAttention(p, fixedClock(attentionNow), method, path, body)
	}
	wantBody(t, serve(http.MethodGet, attentionPath, ""), http.StatusOK, `{"mutes":[]}`)
	wantBody(t, serve(http.MethodPost, attentionPath, muteBody(t, "setup:llm_down", "ack")), http.StatusNoContent, "")
	wantBody(t, serve(http.MethodGet, attentionPath, ""), http.StatusOK,
		`{"mutes":[{"key":"setup:llm_down","until":"2027-01-23T04:00:00Z","created_at":"2026-12-24T04:00:00Z"}]}`)
	for range 2 {
		wantBody(t, serve(http.MethodDelete, deletePath("setup:llm_down"), ""), http.StatusNoContent, "")
	}
	wantBody(t, serve(http.MethodGet, attentionPath, ""), http.StatusOK, `{"mutes":[]}`)
}

// [F1224-480] Only mutes still in force are listed; one ending now has ended.
func TestAttentionHandler_ListSkipsExpired(t *testing.T) {
	p := newAttentionProbe()
	for key, offset := range map[string]time.Duration{
		"kind:due": time.Millisecond, "kind:setup": 0, "kind:tasks_stale": -time.Millisecond,
	} {
		until := attentionNow.Add(offset)
		p.rows[key] = today.Mute{Key: key, Until: &until, CreatedAt: attentionNow}
	}
	p.rows["all"] = today.Mute{Key: "all", CreatedAt: attentionNow}

	rec := serveAttention(p, fixedClock(attentionNow), http.MethodGet, attentionPath, "")
	var body struct {
		Mutes []today.Mute `json:"mutes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %d %s: %v", rec.Code, rec.Body, err)
	}
	var keys []string
	for _, m := range body.Mutes {
		keys = append(keys, m.Key)
	}
	slices.Sort(keys)
	if want := []string{"all", "kind:due"}; !slices.Equal(keys, want) {
		t.Errorf("keys = %v, want %v", keys, want)
	}
}

// [F1224-480] The browser sends the colon encoded; the store gets the key.
func TestAttentionHandler_DeleteDecodesKey(t *testing.T) {
	p := newAttentionProbe()
	p.rows["kind:due"] = today.Mute{Key: "kind:due", CreatedAt: attentionNow}
	rec := serveAttention(p, fixedClock(attentionNow), http.MethodDelete, attentionPath+"/kind%3Adue", "")
	wantBody(t, rec, http.StatusNoContent, "")
	if p.lastDeleted != "kind:due" || len(p.rows) != 0 {
		t.Errorf("deleted %q, rows left %d", p.lastDeleted, len(p.rows))
	}
}
