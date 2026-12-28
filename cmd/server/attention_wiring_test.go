package main

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-co-op/gocron/v2"
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	apimw "github.com/Wayne997035/wayneblacktea/v3/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v3/internal/scheduler"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage"
	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
)

const mutesPath = "/api/attention/mutes"

type attentionServer struct {
	e *echo.Echo
	// svc is the service handed to wireNotices, the one get_progress keeps.
	svc *today.Service
}

// attentionApp is the today and mute routes behind the api group run() builds,
// over real stores and in run()'s order.
func attentionApp(t *testing.T, stores storage.ServerStores, mutationRL echo.MiddlewareFunc) attentionServer {
	t.Helper()
	e := echo.New()
	sessions := stores.WebSession()
	api := e.Group("/api", apimw.APIKeyMiddleware(approvalKey, sessions, wiringOrigin, nil))
	registerSessionRoutes(e, api, handler.NewAuthSessionHandler(approvalKey, sessions, nil), passThrough)
	svc := today.New(stores.GTD(), stores.Proposal())
	registerTodayRoutes(e, api, handler.NewTodayHandler(wireNotices(svc, stores)))
	registerAttentionRoutes(api, handler.NewAttentionHandler(stores.AttentionMute(), nil), mutationRL)
	return attentionServer{e: e, svc: svc}
}

// [F1224-482] All three routes need a credential, and a cookie write its origin.
func TestAttentionRoutes_RequireAuth(t *testing.T) {
	e := attentionApp(t, wiringStores(t), passThrough).e
	key := map[string]string{"X-API-Key": approvalKey}
	const forever = `{"key":"kind:due","mode":"forever"}`
	const other = `{"key":"kind:setup","mode":"forever"}`
	const one = mutesPath + "/kind%3Adue"
	if rec := personaRequest(e, http.MethodPost, mutesPath, forever, key); rec.Code != http.StatusNoContent {
		t.Fatalf("POST with key = %d %s, want 204", rec.Code, rec.Body)
	}
	for method, path := range map[string]string{
		http.MethodGet: mutesPath, http.MethodPost: mutesPath, http.MethodDelete: one,
	} {
		if rec := personaRequest(e, method, path, other, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without credential = %d, want 401", method, rec.Code)
		}
	}

	login := personaRequest(e, http.MethodPost, "/api/session", "", key)
	cookies := login.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("login = %d %s, no cookie", login.Code, login.Body)
	}
	evil := map[string]string{"Origin": "http://evil.example"}
	for method, path := range map[string]string{http.MethodPost: mutesPath, http.MethodDelete: one} {
		rec := personaRequest(e, method, path, other, evil, cookies...)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "bad_origin") {
			t.Errorf("%s from a wrong origin = %d %s, want 403 bad_origin", method, rec.Code, rec.Body)
		}
	}
	list := personaRequest(e, http.MethodGet, mutesPath, "", key)
	if body := list.Body.String(); strings.Count(body, `"key"`) != 1 || !strings.Contains(body, `"key":"kind:due"`) {
		t.Errorf("mutes = %s, want only kind:due", body)
	}
	good := personaRequest(e, http.MethodPost, mutesPath, other,
		map[string]string{"Origin": wiringOrigin}, cookies...)
	if good.Code != http.StatusNoContent {
		t.Errorf("control: cookie with its origin = %d %s, want 204", good.Code, good.Body)
	}
}

// [F1224-482] The writes go through the mutation limiter, the list does not.
func TestAttentionRoutes_WritesAreRateLimited(t *testing.T) {
	limited := 0
	e := attentionApp(t, wiringStores(t), func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			limited++
			return next(c)
		}
	}).e
	key := map[string]string{"X-API-Key": approvalKey}
	for _, step := range []struct {
		method, path, body string
		status, calls      int
	}{
		{http.MethodGet, mutesPath, "", http.StatusOK, 0},
		{http.MethodPost, mutesPath, `{"key":"kind:due","mode":"forever"}`, http.StatusNoContent, 1},
		{http.MethodDelete, mutesPath + "/kind%3Adue", "", http.StatusNoContent, 2},
	} {
		rec := personaRequest(e, step.method, step.path, step.body, key)
		if rec.Code != step.status || limited != step.calls {
			t.Errorf("%s = %d limiter calls = %d, want %d and %d",
				step.method, rec.Code, limited, step.status, step.calls)
		}
	}
}

// attentionNotice reads the notice of GET /api/today, nil when the key is absent.
func attentionNotice(t *testing.T, e *echo.Echo) *today.Notice {
	t.Helper()
	rec := personaRequest(e, http.MethodGet, "/api/today", "", map[string]string{"X-API-Key": approvalKey})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/today = %d %s", rec.Code, rec.Body)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	raw, ok := body["notice"]
	if !ok {
		return nil
	}
	n := &today.Notice{}
	if err := json.Unmarshal(raw, n); err != nil {
		t.Fatalf("decode notice %s: %v", raw, err)
	}
	return n
}

// [F1224-483] On the real stores a dismissed reminder is gone at once and comes
// back when reopened; the service get_progress keeps never gets one.
func TestAttentionWiring_AckHidesNotice(t *testing.T) {
	for name, open := range map[string]func(*testing.T) storage.ServerStores{
		"sqlite": wiringStores, "postgres": postgresWiringStores,
	} {
		t.Run(name, func(t *testing.T) {
			stores := open(t)
			due := time.Now().Add(-3 * 24 * time.Hour)
			if _, err := stores.GTD().CreateTask(context.Background(),
				gtd.CreateTaskParams{Title: "renew the domain", DueDate: &due}); err != nil {
				t.Fatalf("CreateTask: %v", err)
			}
			app := attentionApp(t, stores, passThrough)
			key := map[string]string{"X-API-Key": approvalKey}

			n := attentionNotice(t, app.e)
			if n == nil || n.Kind != "due" || n.When != "overdue" {
				t.Fatalf("notice = %+v, want an overdue task", n)
			}
			ack := `{"key":"` + n.Key + `","mode":"ack"}`
			codes := make([]int, 2)
			var wg sync.WaitGroup
			for i := range codes {
				wg.Add(1)
				go func() {
					defer wg.Done()
					codes[i] = personaRequest(app.e, http.MethodPost, mutesPath, ack, key).Code
				}()
			}
			wg.Wait()
			if codes[0] != http.StatusNoContent || codes[1] != http.StatusNoContent {
				t.Errorf("concurrent ack = %v, want 204 twice", codes)
			}
			list := personaRequest(app.e, http.MethodGet, mutesPath, "", key)
			if got := strings.Count(list.Body.String(), `"key"`); got != 1 {
				t.Errorf("mutes = %s, want one", list.Body)
			}
			if got := attentionNotice(t, app.e); got != nil {
				t.Errorf("notice after ack = %+v, want none", got)
			}
			rec := personaRequest(app.e, http.MethodDelete, mutesPath+"/"+url.QueryEscape(n.Key), "", key)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("DELETE = %d %s", rec.Code, rec.Body)
			}
			if got := attentionNotice(t, app.e); got == nil || got.Key != n.Key {
				t.Errorf("notice after reopening = %+v, want %s", got, n.Key)
			}
			if got := app.svc.Build(context.Background(), time.Now()).Notice; got != nil {
				t.Errorf("the service passed to wireNotices has notice %+v, want none", got)
			}
		})
	}
}

const (
	attentionSetupCall = "progress.SetSetupSource("
	attentionTodayCall = "registerTodayRoutes(e, api, handler.NewTodayHandler(wireNotices(progress, stores)))"
	attentionMuteCall  = "registerAttentionRoutes(api, " +
		"handler.NewAttentionHandler(stores.AttentionMute(), nil), mutationRL)"
)

// checkAttentionWiring reports what is wrong with how func run of src mounts the
// reminder: both statements once, verbatim, after the setup source is set (the
// copy would miss it) and before the server starts.
func checkAttentionWiring(src string) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "main.go", src, 0)
	if err != nil {
		return nil, err
	}
	var top []string
	if fn := findFuncDecl(file, "run"); fn != nil {
		for _, stmt := range fn.Body.List {
			var b strings.Builder
			if err := printer.Fprint(&b, fset, ast.Node(stmt)); err != nil {
				return nil, err
			}
			top = append(top, b.String())
		}
	}
	index := func(prefix string) int {
		return slices.IndexFunc(top, func(s string) bool { return strings.HasPrefix(s, prefix) })
	}
	setup, start := index(attentionSetupCall), index("if err := e.Start(")
	if setup < 0 || start < 0 {
		return []string{"run does not set the setup source or start the server"}, nil
	}
	var problems []string
	for _, want := range []string{attentionTodayCall, attentionMuteCall} {
		at := slices.Index(top, want)
		switch {
		case at < 0 || slices.Index(top[at+1:], want) >= 0:
			problems = append(problems, "run must have exactly once: "+want)
		case at < setup || at > start:
			problems = append(problems, "must be between SetSetupSource and e.Start: "+want)
		}
	}
	return problems, nil
}

// [F1224-483] run() serves the reminder and the mute routes.
func TestAttentionWiring_RunMounts(t *testing.T) {
	raw, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	src := string(raw)
	problems, err := checkAttentionWiring(src)
	if err != nil || len(problems) != 0 {
		t.Fatalf("problems = %v err = %v", problems, err)
	}

	// The whole setup line, to move it.
	from := strings.Index(src, attentionSetupCall)
	setupLine := src[from : from+strings.Index(src[from:], "\n")+1]
	edit := func(call, old, repl string) string {
		return strings.Replace(src, call, strings.Replace(call, old, repl, 1), 1)
	}
	moved := strings.Replace(src, setupLine, "", 1)
	for name, bad := range map[string]string{
		"service not wired": edit(attentionTodayCall, "wireNotices(progress, stores)", "progress"),
		"no mute routes":    strings.Replace(src, attentionMuteCall, "", 1),
		"on the root":       edit(attentionMuteCall, "(api,", `(e.Group("/api"),`),
		"no limiter":        edit(attentionMuteCall, "mutationRL)", "nil)"),
		"setup source late": strings.Replace(moved, attentionTodayCall, attentionTodayCall+"\n\t"+setupLine, 1),
	} {
		if bad == src || bad == moved {
			t.Fatalf("%s: replacement did not apply -- test is stale", name)
		}
		got, err := checkAttentionWiring(bad)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(got) == 0 {
			t.Errorf("%s: not reported", name)
		} else {
			t.Logf("%s: reported %v", name, got)
		}
	}
}

// [F1224-484] A watched job that fails under the real scheduler is still on the
// page after a restart.
func TestAttentionWiring_JobFailureReachesToday(t *testing.T) {
	const job = "daily-pending-proposals-prune"
	for name, open := range map[string]func(*testing.T) storage.ServerStores{
		"sqlite": wiringStores, "postgres": postgresWiringStores,
	} {
		t.Run(name, func(t *testing.T) {
			stores := open(t)
			ctx := context.Background()
			// Each statement is written out at its call; both backends accept both.
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatalf("rename pending_proposals: %v", err)
				}
			}
			move := func(restore bool) {
				t.Helper()
				pool := stores.PgxPool()
				var err error
				switch {
				case pool != nil && restore:
					_, err = pool.Exec(ctx, `ALTER TABLE pending_proposals_gone RENAME TO pending_proposals`)
				case pool != nil:
					_, err = pool.Exec(ctx, `ALTER TABLE pending_proposals RENAME TO pending_proposals_gone`)
				case restore:
					_, err = stores.SqliteDB().SqlConn().ExecContext(ctx,
						`ALTER TABLE pending_proposals_gone RENAME TO pending_proposals`)
				default:
					_, err = stores.SqliteDB().SqlConn().ExecContext(ctx,
						`ALTER TABLE pending_proposals RENAME TO pending_proposals_gone`)
				}
				must(err)
			}
			move(false)
			// runPrunerJob waits for the condition; here it is the record.
			runPrunerJob(t, stores, job, func() bool {
				at, err := buildActivityStore(stores).LatestActionAt(ctx, today.JobFailedAction+job)
				if err != nil {
					t.Fatalf("LatestActionAt: %v", err)
				}
				return at != nil
			})
			move(true)

			// Built only now: the first page opened after a restart.
			n := attentionNotice(t, attentionApp(t, stores, passThrough).e)
			if n == nil || n.Kind != "job_failed" || n.Ref != job {
				t.Errorf("notice = %+v, want job_failed of %s", n, job)
			}
		})
	}
}

// [F1224-484] Mutes that ended 30 days ago are deleted; newer ones and the ones
// without an end stay.
func TestAttentionMutePruner_BothBackends(t *testing.T) {
	for name, open := range map[string]func(*testing.T) storage.ServerStores{
		"sqlite": wiringStores, "postgres": postgresWiringStores,
	} {
		t.Run(name, func(t *testing.T) {
			stores := open(t)
			ctx, mutes, now := context.Background(), stores.AttentionMute(), time.Now().UTC()
			daysAgo := func(days int) *time.Time {
				at := now.AddDate(0, 0, -days)
				return &at
			}
			for key, until := range map[string]*time.Time{
				"kind:due": daysAgo(31), "kind:setup": daysAgo(29), "all": nil,
			} {
				if err := mutes.PutMute(ctx, key, until, now); err != nil {
					t.Fatalf("PutMute %s: %v", key, err)
				}
			}
			keys := func() []string {
				rows, err := mutes.ListMutes(ctx)
				if err != nil {
					t.Fatalf("ListMutes: %v", err)
				}
				var out []string
				for _, m := range rows {
					out = append(out, m.Key)
				}
				slices.Sort(out)
				return out
			}
			runPrunerJob(t, stores, "daily-attention_mute-prune", func() bool {
				return !slices.Contains(keys(), "kind:due")
			})
			if got, want := keys(), []string{"all", "kind:setup"}; !slices.Equal(got, want) {
				t.Errorf("keys left = %v, want %v", got, want)
			}
		})
	}
}

// capturedSender keeps what the scheduler sends.
type capturedSender chan string

func (c capturedSender) Send(_ context.Context, message string) error {
	c <- message
	return nil
}

// [F1224-683] The scheduler registerNoticeJobs wires reports a failure found in
// the real activity log.
func TestMorningWiring_FailureReachesDiscord(t *testing.T) {
	for name, open := range map[string]func(*testing.T) storage.ServerStores{
		"sqlite": wiringStores, "postgres": postgresWiringStores,
	} {
		t.Run(name, func(t *testing.T) {
			stores := open(t)
			sent := make(capturedSender, 1)
			sched, err := scheduler.New(stores.Learning(), sent, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			if err != nil {
				t.Fatalf("scheduler.New: %v", err)
			}
			if err := registerNoticeJobs(sched, stores); err != nil {
				t.Fatalf("registerNoticeJobs: %v", err)
			}
			action := today.JobFailedAction + "daily-notion-briefing"
			if err := stores.GTD().LogActivity(context.Background(), "scheduler", action, nil, ""); err != nil {
				t.Fatalf("LogActivity: %v", err)
			}

			var found []gocron.Job
			for _, j := range schedulerJobs(t, sched) {
				if j.Name() == "daily-review-reminder" {
					found = append(found, j)
				}
			}
			if len(found) != 1 {
				t.Fatalf("jobs named daily-review-reminder = %d, want 1", len(found))
			}
			sched.Start()
			defer sched.Stop()
			if err := found[0].RunNow(); err != nil {
				t.Fatalf("RunNow: %v", err)
			}
			// RunNow only queues the job.
			select {
			case msg := <-sent:
				if !strings.Contains(msg, "Notion 早報") {
					t.Errorf("message = %q, want it to name Notion 早報", msg)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no message was sent")
			}
		})
	}
}
