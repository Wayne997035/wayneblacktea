package handler_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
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

// [F1224-481] An unknown key or mode, or a body that is not one small object,
// changes nothing. Each case has one thing wrong.
func TestAttentionHandler_RejectsBadKeyOrMode(t *testing.T) {
	const invalid, tooLarge = `{"error":"invalid_request"}`, `{"error":"request_too_large"}`
	valid := muteBody(t, "setup:llm_down", "ack")
	padded := func(n int) string { return valid + strings.Repeat(" ", n-len(valid)) }
	cases := map[string]struct {
		method, path, body string
		status             int
		want               string
	}{
		"all with ack":        {body: muteBody(t, "all", "ack"), status: 400, want: invalid},
		"unknown key":         {body: muteBody(t, "x:y", "ack"), status: 400, want: invalid},
		"key of 129":          {body: muteBody(t, "setup:"+strings.Repeat("a", 123), "ack"), status: 400, want: invalid},
		"unknown kind":        {body: muteBody(t, "kind:nope", "forever"), status: 400, want: invalid},
		"kind with tomorrow":  {body: muteBody(t, "kind:due", "tomorrow"), status: 400, want: invalid},
		"one notice for good": {body: muteBody(t, "setup:llm_down", "forever"), status: 400, want: invalid},
		"unknown mode":        {body: muteBody(t, "setup:llm_down", "later"), status: 400, want: invalid},
		"empty body":          {body: "", status: 400, want: invalid},
		"null":                {body: "null", status: 400, want: invalid},
		"array":               {body: "[]", status: 400, want: invalid},
		"trailing object":     {body: valid + "{}", status: 400, want: invalid},
		"1025 bytes":          {body: padded(1025), status: 413, want: tooLarge},
		"delete unknown key": {
			method: http.MethodDelete, path: attentionPath + "/x%3Ay", status: 400, want: invalid,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			method, path := tc.method, tc.path
			if method == "" {
				method, path = http.MethodPost, attentionPath
			}
			p := newAttentionProbe()
			wantBody(t, serveAttention(p, fixedClock(attentionNow), method, path, tc.body), tc.status, tc.want)
			if p.puts != 0 || p.deletes != 0 {
				t.Errorf("puts = %d deletes = %d, want 0 and 0", p.puts, p.deletes)
			}
		})
	}
	t.Run("control: 1024 bytes", func(t *testing.T) {
		p := newAttentionProbe()
		rec := serveAttention(p, fixedClock(attentionNow), http.MethodPost, attentionPath, padded(1024))
		wantBody(t, rec, http.StatusNoContent, "")
		if p.puts != 1 {
			t.Errorf("puts = %d, want 1", p.puts)
		}
	})
}

// [F1224-481] The server computes the end from its own clock.
func TestAttentionHandler_TomorrowIsTaipeiMidnight(t *testing.T) {
	// 23:30 on 2026-12-24 in Taipei.
	now := time.Date(2026, 12, 24, 15, 30, 0, 0, time.UTC)
	p := newAttentionProbe()
	rec := serveAttention(p, fixedClock(now), http.MethodPost, attentionPath,
		muteBody(t, "setup:llm_down", "tomorrow"))
	wantBody(t, rec, http.StatusNoContent, "")
	want := time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)
	if p.lastUntil == nil || !p.lastUntil.Equal(want) {
		t.Errorf("until = %v, want %v", p.lastUntil, want)
	}
	if !p.lastNow.Equal(now) {
		t.Errorf("now = %v, want the injected %v", p.lastNow, now)
	}
}

type noticeTaskSource []db.Task

func (s noticeTaskSource) TasksFiltered(_ context.Context, f gtd.TaskFilter) ([]db.Task, error) {
	if f.Status != "active" {
		return nil, nil
	}
	return s, nil
}

type noticeProposalSource []db.PendingProposal

func (s noticeProposalSource) ListPending(context.Context) ([]db.PendingProposal, error) {
	return s, nil
}

type noticeClock map[string]time.Time

func (c noticeClock) LatestActionAt(_ context.Context, action string) (*time.Time, error) {
	if at, ok := c[action]; ok {
		return &at, nil
	}
	return nil, nil
}

// [F1224-481] Every shape of key the rules produce can be sent back to be muted
// and lifted.
func TestAttentionHandler_AcceptsEveryGeneratedKeyShape(t *testing.T) {
	now := attentionNow
	at := func(d time.Duration) pgtype.Timestamptz {
		return pgtype.Timestamptz{Time: now.Add(d), Valid: true}
	}
	text := func(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }
	svc := today.New(
		noticeTaskSource{
			{ID: uuid.New(), Title: "due", Assignee: text("claude"), DueDate: at(0), UpdatedAt: at(0)},
			{ID: uuid.New(), Title: "old", Assignee: text("human"), UpdatedAt: at(-8 * 24 * time.Hour)},
		},
		noticeProposalSource{{ID: uuid.New(), Type: "task", ProposedBy: text("human"), CreatedAt: at(-96 * time.Hour)}},
	)
	svc.SetSetupSource(func(context.Context) []today.SetupItem {
		return []today.SetupItem{{ID: "llm_down", Title: "down"}}
	})
	p := newAttentionProbe()
	svc.SetNoticeSources(p, noticeClock{today.JobFailedAction + "daily-notion-briefing": now.Add(-time.Hour)})

	send := func(method, path, body string) {
		t.Helper()
		wantBody(t, serveAttention(p, fixedClock(now), method, path, body), http.StatusNoContent, "")
	}
	var kinds []string
	for range 5 {
		n := svc.Build(context.Background(), now).Notice
		if n == nil {
			t.Fatalf("no notice after %v", kinds)
		}
		kinds = append(kinds, n.Kind)
		send(http.MethodPost, attentionPath, muteBody(t, n.Key, "ack"))
		send(http.MethodPost, attentionPath, muteBody(t, n.Key, "tomorrow"))
		send(http.MethodDelete, deletePath(n.Key), "")
		send(http.MethodPost, attentionPath, muteBody(t, "kind:"+n.Kind, "forever"))
	}
	if want := []string{"setup", "due", "job_failed", "proposals_waiting", "tasks_stale"}; !slices.Equal(kinds, want) {
		t.Errorf("kinds = %v, want %v", kinds, want)
	}
	if n := svc.Build(context.Background(), now).Notice; n != nil {
		t.Errorf("notice = %+v, want none", n)
	}
}

// [F1224-482] A failing store gives one constant answer, and every store call
// has at most five seconds.
func TestAttentionHandler_StoreFailure_ConstantError(t *testing.T) {
	boom := errors.New("secret-dsn")
	p := newAttentionProbe()
	p.listErr, p.putErr, p.delErr = boom, boom, boom
	for _, req := range []struct{ method, path, body string }{
		{http.MethodGet, attentionPath, ""},
		{http.MethodPost, attentionPath, muteBody(t, "setup:llm_down", "ack")},
		{http.MethodDelete, deletePath("kind:due"), ""},
	} {
		rec := serveAttention(p, fixedClock(attentionNow), req.method, req.path, req.body)
		wantBody(t, rec, http.StatusInternalServerError, `{"error":"attention_unavailable"}`)
	}
	if len(p.deadlines) != 3 {
		t.Fatalf("store calls = %d, want 3", len(p.deadlines))
	}
	for i, left := range p.deadlines {
		if left <= 0 || left > 5*time.Second {
			t.Errorf("call %d: time left %v, want a deadline of at most 5s", i, left)
		}
	}
}
