package handler_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/buildinfo"
	"github.com/Wayne997035/wayneblacktea/v3/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	apimw "github.com/Wayne997035/wayneblacktea/v3/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v3/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v3/internal/proposal"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
)

const todayTestKey = "today-test-key-0123456789"

type todayBackend struct {
	tasks interface {
		today.TaskSource
		CreateTask(ctx context.Context, p gtd.CreateTaskParams) (*db.Task, error)
	}
	proposals interface {
		today.ProposalSource
		Create(ctx context.Context, p proposal.CreateParams) (*db.PendingProposal, error)
	}
	// finish sets a task's status and completion time.
	finish func(t *testing.T, id uuid.UUID, status string)
}

func forTodayBackends(t *testing.T, fn func(t *testing.T, b todayBackend)) {
	t.Helper()
	const update = `UPDATE tasks SET status = $1, assignee = 'claude', completed_at = $2 WHERE id = $3`
	completedAt := func(status string) *time.Time {
		if status != "completed" {
			return nil
		}
		now := time.Now().UTC()
		return &now
	}
	t.Run("sqlite", func(t *testing.T) {
		d, err := wbtsqlite.Open(context.Background(), filepath.Join(t.TempDir(), "today.db"), uuid.NewString())
		if err != nil {
			t.Fatalf("open sqlite: %v", err)
		}
		t.Cleanup(func() { _ = d.Close() })
		fn(t, todayBackend{
			tasks:     wbtsqlite.NewGTDStore(d),
			proposals: wbtsqlite.NewProposalStore(d),
			finish: func(t *testing.T, id uuid.UUID, status string) {
				t.Helper()
				var at any
				if done := completedAt(status); done != nil {
					at = done.Format("2006-01-02T15:04:05.000Z07:00")
				}
				if err := d.ExecContext(context.Background(), update, status, at, id.String()); err != nil {
					t.Fatalf("update task: %v", err)
				}
			},
		})
	})
	t.Run("postgres", func(t *testing.T) {
		pool := openGoalProjectTestPgPool(t)
		ws := uuid.New()
		t.Cleanup(func() {
			for _, q := range []string{
				`DELETE FROM tasks WHERE workspace_id = $1`,
				`DELETE FROM pending_proposals WHERE workspace_id = $1`,
			} {
				if _, err := pool.Exec(context.Background(), q, ws); err != nil {
					t.Logf("cleanup: %v", err)
				}
			}
		})
		fn(t, todayBackend{
			tasks:     gtd.NewStore(pool, &ws),
			proposals: proposal.NewStore(pool, &ws),
			finish: func(t *testing.T, id uuid.UUID, status string) {
				t.Helper()
				if _, err := pool.Exec(context.Background(), update, status, completedAt(status), id); err != nil {
					t.Fatalf("update task: %v", err)
				}
			},
		})
	})
}

// seed adds two running tasks, one for the user, one finished and one proposal.
func (b todayBackend) seed(t *testing.T) {
	t.Helper()
	for title, status := range map[string]string{
		"run one": "in_progress", "run two": "in_progress", "finished": "completed", "mine": "",
	} {
		params := gtd.CreateTaskParams{Title: title}
		if status == "" {
			params.Assignee = "human"
		}
		task, err := b.tasks.CreateTask(context.Background(), params)
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		if status != "" {
			b.finish(t, task.ID, status)
		}
	}
	if _, err := b.proposals.Create(context.Background(), proposal.CreateParams{
		Type: proposal.TypeTask, Payload: []byte(`{"title":"approve me"}`),
	}); err != nil {
		t.Fatalf("Create proposal: %v", err)
	}
}

// todayAPI mounts the handler the way the server does: behind the api key.
func todayAPI(svc *today.Service) *echo.Echo {
	e := echo.New()
	api := e.Group("/api", apimw.APIKeyMiddleware(todayTestKey, nil, "", nil))
	api.GET("/today", handler.NewTodayHandler(svc).GetToday)
	return e
}

func getToday(e *echo.Echo, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/today", nil)
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

type todayBody struct {
	GeneratedAt string        `json:"generated_at"`
	Timezone    string        `json:"timezone"`
	Day         string        `json:"day"`
	Version     today.Version `json:"version"`
	Doing       today.Bucket[today.DoingItem]
	Waiting     today.Bucket[today.WaitingItem]
	DoneToday   today.Bucket[today.DoneItem] `json:"done_today"`
}

func decodeToday(t *testing.T, rec *httptest.ResponseRecorder) todayBody {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var body todayBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return body
}

// [F1224-276]
func TestTodayHandler_AuthAndEmptyArrays(t *testing.T) {
	forTodayBackends(t, func(t *testing.T, b todayBackend) {
		e := todayAPI(today.New(b.tasks, b.proposals))
		if rec := getToday(e, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("no key: status = %d, want 401", rec.Code)
		}
		rec := getToday(e, todayTestKey)
		body := decodeToday(t, rec)
		for _, block := range []string{"doing", "waiting", "done_today"} {
			want := `"` + block + `":{"items":[],"total":0,"truncated":false}`
			if !strings.Contains(rec.Body.String(), want) {
				t.Errorf("missing %s in %s", want, rec.Body)
			}
		}
		if _, err := time.Parse(time.RFC3339, body.GeneratedAt); err != nil || body.Timezone != "Asia/Taipei" ||
			!strings.HasPrefix(body.GeneratedAt, body.Day) {
			t.Errorf("generated_at=%q day=%q timezone=%q", body.GeneratedAt, body.Day, body.Timezone)
		}
	})
}

// The version is what was linked in, never a literal.
// [F1224-276]
func TestTodayHandler_Version(t *testing.T) {
	forTodayBackends(t, func(t *testing.T, b todayBackend) {
		e := todayAPI(today.New(b.tasks, b.proposals))
		got := decodeToday(t, getToday(e, todayTestKey)).Version
		if want := (today.Version{Version: "dev", Commit: "none", BuildDate: "unknown"}); got != want {
			t.Errorf("version without ldflags = %+v, want %+v", got, want)
		}
		version, commit, date := buildinfo.Version, buildinfo.Commit, buildinfo.Date
		t.Cleanup(func() { buildinfo.Version, buildinfo.Commit, buildinfo.Date = version, commit, date })
		buildinfo.Version, buildinfo.Commit, buildinfo.Date = "v3.0.0", "abcdef0123456789", "2026-12-24T00:00:00Z"
		got = decodeToday(t, getToday(e, todayTestKey)).Version
		want := today.Version{Version: "v3.0.0", Commit: "abcdef0123456789", BuildDate: "2026-12-24T00:00:00Z"}
		if got != want {
			t.Errorf("injected version = %+v, want %+v", got, want)
		}
	})
}

// The page and the chat read one Service at the same time. Run with -race.
// [F1224-275]
func TestToday_ConcurrentReads(t *testing.T) {
	d, err := wbtsqlite.Open(context.Background(), filepath.Join(t.TempDir(), "today.db"), uuid.NewString())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	svc := today.New(wbtsqlite.NewGTDStore(d), wbtsqlite.NewProposalStore(d))
	reg, err := capability.NewRegistry(capability.NewGetProgress(svc))
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	gw, err := capability.NewGateway(reg, wbtsqlite.NewRuntimeActionStore(d))
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	e := todayAPI(svc)

	var wg sync.WaitGroup
	for range 20 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			out := gw.Invoke(context.Background(), capability.Invocation{
				RunID: uuid.New(), Name: "get_progress", Args: json.RawMessage(`{}`),
				Principal: policy.Principal{Kind: policy.KindHuman, ID: "t"},
			})
			if out.Status != capability.StatusExecuted {
				t.Errorf("Invoke = %s %s", out.Status, out.ErrorCode)
			}
		}()
		go func() {
			defer wg.Done()
			if rec := getToday(e, todayTestKey); rec.Code != http.StatusOK {
				t.Errorf("GET = %d", rec.Code)
			}
		}()
	}
	wg.Wait()
}

// evidenceTitles splits get_progress evidence into the titles under each heading.
func evidenceTitles(evidence string) map[string][]string {
	out := map[string][]string{}
	block := ""
	for _, line := range strings.Split(evidence, "\n") {
		switch {
		case strings.HasSuffix(line, "):"):
			block = line
		case strings.HasPrefix(line, "- "):
			out[block] = append(out[block], strings.TrimPrefix(line, "- "))
		}
	}
	for _, titles := range out {
		slices.Sort(titles)
	}
	return out
}

func progressOf(t *testing.T, svc *today.Service) string {
	t.Helper()
	reg := capability.NewGetProgress(svc)
	args, err := reg.Normalize(json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	res, err := reg.Capability.Execute(context.Background(), capability.Request{Args: args})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	return res.Evidence
}

type brokenProposals struct{}

func (brokenProposals) ListPending(context.Context) ([]db.PendingProposal, error) {
	return nil, errors.New("proposals are down")
}

// [F1224-275]
func TestToday_EndpointAndCapabilityAgree(t *testing.T) {
	t.Run("same_titles_and_totals", func(t *testing.T) {
		forTodayBackends(t, func(t *testing.T, b todayBackend) {
			b.seed(t)
			svc := today.New(b.tasks, b.proposals)
			svc.SetSetupSource(func(context.Context) []today.SetupItem {
				return []today.SetupItem{{ID: "llm_down", Title: "models are down"}}
			})
			body := decodeToday(t, getToday(todayAPI(svc), todayTestKey))
			var doing, waiting, done []string
			for _, it := range body.Doing.Items {
				doing = append(doing, it.Title)
			}
			for _, it := range body.Waiting.Items {
				waiting = append(waiting, it.Title)
			}
			for _, it := range body.DoneToday.Items {
				done = append(done, it.Title)
			}
			slices.Sort(doing)
			slices.Sort(waiting)
			if !slices.Equal(doing, []string{"run one", "run two"}) ||
				!slices.Equal(waiting, []string{"approve me", "mine", "models are down"}) ||
				!slices.Equal(done, []string{"finished"}) {
				t.Errorf("endpoint: doing=%q waiting=%q done=%q", doing, waiting, done)
			}
			evidence := progressOf(t, svc)
			got := evidenceTitles(evidence)
			for heading, want := range map[string][]string{
				"Doing (total 2):":          doing,
				"Waiting on you (total 3):": waiting,
				"Done today (total 1):":     done,
			} {
				if !slices.Equal(got[heading], want) {
					t.Errorf("%s capability has %q, endpoint has %q\n%s", heading, got[heading], want, evidence)
				}
			}
		})
	})

	t.Run("a_broken_source_is_unavailable_in_both", func(t *testing.T) {
		forTodayBackends(t, func(t *testing.T, b todayBackend) {
			b.seed(t)
			svc := today.New(b.tasks, brokenProposals{})
			body := decodeToday(t, getToday(todayAPI(svc), todayTestKey))
			if body.Waiting.Error != "unavailable" || len(body.Waiting.Items) != 0 ||
				len(body.Doing.Items) != 2 || len(body.DoneToday.Items) != 1 {
				t.Errorf("endpoint = %+v", body)
			}
			evidence := progressOf(t, svc)
			for _, part := range []string{
				"Waiting on you (total unavailable):\nunavailable\n",
				"Doing (total 2):\n- ", "Done today (total 1):\n- finished",
			} {
				if !strings.Contains(evidence, part) {
					t.Errorf("missing %q in:\n%s", part, evidence)
				}
			}
		})
	})
}
