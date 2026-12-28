package main

import (
	"context"
	"encoding/json"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v3/internal/knowledge"
	apimw "github.com/Wayne997035/wayneblacktea/v3/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v3/internal/operator"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
)

const operatorsPath = "/api/operators"

// operatorReply is two knowledge proposals for 1000 input and 200 output
// tokens: 200 micro USD on claude-haiku-5-5.
const operatorReply = `{"id":"msg_op","type":"message","role":"assistant","model":"claude-haiku-5-5",` +
	`"content":[{"type":"text","text":"[{\"title\":\"OP-TITLE-1\",\"content\":\"OP-CONTENT-1\"},` +
	`{\"title\":\"OP-TITLE-2\",\"content\":\"OP-CONTENT-2\"}]"}],` +
	`"stop_reason":"end_turn","usage":{"input_tokens":1000,"output_tokens":200}}`

var operatorKeys = []string{"activity_review", "activity_digest", "knowledge_digest", "playbook_review"}

// seedOperatorWork gives each of the four operators something to do.
func seedOperatorWork(t *testing.T, stores storage.ServerStores) {
	t.Helper()
	ctx := context.Background()
	for _, n := range []string{"1", "2", "3", "4", "5"} {
		if err := stores.GTD().LogActivity(ctx, "wiring/agent", "OP-ACT-"+n, nil, ""); err != nil {
			t.Fatalf("LogActivity: %v", err)
		}
	}
	for _, n := range []string{"1", "2", "3"} {
		if _, err := stores.Decision().Log(ctx, decision.LogParams{
			Title: "OP-DECISION-" + n, Context: "c", Decision: "d", Rationale: "r", Source: decision.SourceManual,
		}); err != nil {
			t.Fatalf("Log decision: %v", err)
		}
		if _, err := stores.Knowledge().AddItem(ctx, knowledge.AddItemParams{
			Type: "til", Title: "OP-ITEM-" + n, Content: "content " + n, Tags: []string{"alpha", "beta"},
		}); err != nil {
			t.Fatalf("AddItem: %v", err)
		}
	}
}

// operatorClock is the clock a test moves by hand.
type operatorClock struct{ at atomic.Pointer[time.Time] }

// newOperatorClock starts on Saturday 2026-12-26 22:00 in Taipei.
func newOperatorClock() *operatorClock {
	c := &operatorClock{}
	c.set(time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC))
	return c
}

func (c *operatorClock) set(at time.Time) { c.at.Store(&at) }

func (c *operatorClock) now() time.Time { return *c.at.Load() }

// startOperators is the service run() builds, shut down before stores close.
func startOperators(t *testing.T, stores storage.ServerStores, now func() time.Time) *operator.Service {
	t.Helper()
	svc := newOperatorService(stores, wireAI(stores), now)
	t.Cleanup(svc.Shutdown)
	return svc
}

// operatorApp is the operator and run history routes behind the api group run()
// builds.
func operatorApp(
	t *testing.T, stores storage.ServerStores, svc *operator.Service, mutationRL echo.MiddlewareFunc,
) *echo.Echo {
	t.Helper()
	e := echo.New()
	sessions := stores.WebSession()
	api := e.Group("/api", apimw.APIKeyMiddleware(approvalKey, sessions, wiringOrigin, nil))
	registerSessionRoutes(e, api, handler.NewAuthSessionHandler(approvalKey, sessions, nil), passThrough)
	registerOperatorRoutes(api, handler.NewOperatorHandler(svc), mutationRL)
	registerRunRoutes(api, newRunHandler(stores))
	return e
}

func operatorRequest(e *echo.Echo, method, path string) *httptest.ResponseRecorder {
	return personaRequest(e, method, path, "", map[string]string{"X-API-Key": approvalKey})
}

// control posts one action and holds it to status.
func control(t *testing.T, e *echo.Echo, key, action string, status int) string {
	t.Helper()
	rec := operatorRequest(e, http.MethodPost, operatorsPath+"/"+key+"/"+action)
	if rec.Code != status {
		t.Fatalf("%s %s = %d %s, want %d", action, key, rec.Code, rec.Body, status)
	}
	return rec.Body.String()
}

func getOperators(t *testing.T, e *echo.Echo) (operator.Overview, string) {
	t.Helper()
	rec := operatorRequest(e, http.MethodGet, operatorsPath)
	var out operator.Overview
	if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("GET %s = %d %s", operatorsPath, rec.Code, rec.Body)
	}
	return out, rec.Body.String()
}

func operatorView(t *testing.T, o operator.Overview, key string) operator.View {
	t.Helper()
	i := slices.IndexFunc(o.Operators, func(v operator.View) bool { return v.Key == key })
	if i < 0 {
		t.Fatalf("no operator %s in %+v", key, o)
	}
	return o.Operators[i]
}

// waitOperators reads until no operator is running.
func waitOperators(t *testing.T, list func() operator.Overview) operator.Overview {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		o := list()
		if !slices.ContainsFunc(o.Operators, func(v operator.View) bool { return v.Status == "running" }) {
			return o
		}
		if time.Now().After(deadline) {
			t.Fatalf("still running after 5s: %+v", o)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitRoutes(t *testing.T, e *echo.Echo) operator.Overview {
	t.Helper()
	return waitOperators(t, func() operator.Overview {
		o, _ := getOperators(t, e)
		return o
	})
}

func pendingProposals(t *testing.T, stores storage.ServerStores) map[string]int {
	t.Helper()
	rows, err := stores.Proposal().ListPending(context.Background())
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	out := map[string]int{}
	for _, r := range rows {
		out[r.ProposedBy.String]++
	}
	return out
}

func proposalCount(t *testing.T, stores storage.ServerStores) int {
	t.Helper()
	n := 0
	for _, c := range pendingProposals(t, stores) {
		n += c
	}
	return n
}

// runRows counts the stored runs, and those that name their operator.
func runRows(t *testing.T, stores storage.ServerStores) (all, ofOperators int) {
	t.Helper()
	const query = `SELECT COUNT(*), COUNT(operator_id) FROM runtime_runs`
	ctx := context.Background()
	var err error
	if pool := stores.PgxPool(); pool != nil {
		err = pool.QueryRow(ctx, query).Scan(&all, &ofOperators)
	} else {
		err = stores.SqliteDB().SqlConn().QueryRowContext(ctx, query).Scan(&all, &ofOperators)
	}
	if err != nil {
		t.Fatalf("count runs: %v", err)
	}
	return all, ofOperators
}

// checkOperatorKeys fails on a key of the response that the contract does not
// name, at any level.
func checkOperatorKeys(t *testing.T, body string) {
	t.Helper()
	var top map[string]any
	if err := json.Unmarshal([]byte(body), &top); err != nil {
		t.Fatalf("decode: %v", err)
	}
	allowed := map[string]string{
		"": "operators daily_spent_micro_usd daily_limit_micro_usd",
		"operators": "key version manifest status lifecycle failure_streak next_run_at backoff_until " +
			"last_run today_spent_micro_usd dry_run",
		"manifest": "objective schedule capabilities budget",
		"schedule": "weekday hour minute timezone",
		"budget":   "max_input_chars max_calls max_cost_micro_usd max_duration_seconds",
		"last_run": "started_at finished_at outcome error_code proposals cost_micro_usd run_id",
		"dry_run":  "finished_at outcome error_code cost_micro_usd items",
		"items":    "type title content",
	}
	var check func(level string, value any)
	check = func(level string, value any) {
		switch v := value.(type) {
		case []any:
			for _, entry := range v {
				check(level, entry)
			}
		case map[string]any:
			for key, inner := range v {
				if !slices.Contains(strings.Fields(allowed[level]), key) {
					t.Errorf("%q has the key %q, not in the contract", level, key)
				}
				check(key, inner)
			}
		}
	}
	check("", top)
}

// [F1224-605] The six routes over the real service on both backends.
func TestOperatorsWiring_RoutesAndAuth(t *testing.T) {
	for name, open := range runsBackends {
		t.Run(name, func(t *testing.T) {
			useClaudeStub(t, http.StatusOK, operatorReply)
			stores := open(t)
			seedOperatorWork(t, stores)
			svc := startOperators(t, stores, nil)
			e := operatorApp(t, stores, svc, passThrough)

			list, body := getOperators(t, e)
			checkOperatorKeys(t, body)
			var keys []string
			for _, v := range list.Operators {
				keys = append(keys, v.Key)
			}
			if !slices.Equal(keys, operatorKeys) || list.DailyLimitMicroUSD != 100000 {
				t.Fatalf("operators = %v limit %d", keys, list.DailyLimitMicroUSD)
			}
			runTwice(t, e, stores)
			lifecycleControls(t, e)
			checkOperatorAuth(t, e)
			checkOperatorRateLimit(t, stores, svc)
		})
	}
}

// runTwice runs activity_review on new input and then on the same again.
func runTwice(t *testing.T, e *echo.Echo, stores storage.ServerStores) {
	t.Helper()
	const key = "activity_review"
	before := proposalCount(t, stores)
	control(t, e, key, "run", http.StatusAccepted)
	first := operatorView(t, waitRoutes(t, e), key).LastRun
	if first == nil || first.Outcome != operator.OutcomeSucceeded || first.Proposals != 2 ||
		first.CostMicroUSD != 200 || first.RunID == nil {
		t.Fatalf("first run = %+v", first)
	}
	if got := proposalCount(t, stores); got != before+2 {
		t.Errorf("pending proposals = %d, want %d", got, before+2)
	}

	control(t, e, key, "run", http.StatusAccepted)
	second := operatorView(t, waitRoutes(t, e), key).LastRun
	if second == nil || second.Outcome != operator.OutcomeNoNewInput || second.CostMicroUSD != 0 {
		t.Errorf("second run = %+v", second)
	}
	if got := proposalCount(t, stores); got != before+2 {
		t.Errorf("pending proposals after the second run = %d, want %d", got, before+2)
	}
	_, body := getOperators(t, e)
	checkOperatorKeys(t, body)
}

func lifecycleControls(t *testing.T, e *echo.Echo) {
	t.Helper()
	const key = "activity_review"
	for _, step := range []struct {
		action    string
		lifecycle operator.Lifecycle
		scheduled bool
	}{
		{"pause", operator.LifecyclePaused, false},
		{"resume", operator.LifecycleActive, true},
		{"disable", operator.LifecycleDisabled, false},
	} {
		body := control(t, e, key, step.action, http.StatusOK)
		var v operator.View
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
		if v.Key != key || v.Lifecycle != step.lifecycle || (v.NextRunAt != nil) != step.scheduled {
			t.Errorf("%s = %s", step.action, body)
		}
	}
	if body := control(t, e, key, "run", http.StatusConflict); body != `{"error":"operator_disabled"}`+"\n" {
		t.Errorf("run of a disabled operator = %s", body)
	}
	if body := control(t, e, "nope", "run", http.StatusNotFound); body != `{"error":"unknown_operator"}`+"\n" {
		t.Errorf("run of an unknown operator = %s", body)
	}
}

var operatorActions = []string{"pause", "resume", "disable", "run", "dry-run"}

// checkOperatorAuth holds all six routes to a credential, and a cookie write to
// its origin.
func checkOperatorAuth(t *testing.T, e *echo.Echo) {
	t.Helper()
	const posts = operatorsPath + "/activity_digest/"
	if rec := personaRequest(e, http.MethodGet, operatorsPath, "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("GET without credential = %d, want 401", rec.Code)
	}
	login := personaRequest(e, http.MethodPost, "/api/session", "", map[string]string{"X-API-Key": approvalKey})
	cookies := login.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("login = %d %s, no cookie", login.Code, login.Body)
	}
	evil := map[string]string{"Origin": "http://evil.example"}
	for _, action := range operatorActions {
		if rec := personaRequest(e, http.MethodPost, posts+action, "", nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without credential = %d, want 401", action, rec.Code)
		}
		rec := personaRequest(e, http.MethodPost, posts+action, "", evil, cookies...)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "bad_origin") {
			t.Errorf("%s from a wrong origin = %d %s, want 403 bad_origin", action, rec.Code, rec.Body)
		}
	}
	good := personaRequest(e, http.MethodPost, posts+"pause", "",
		map[string]string{"Origin": wiringOrigin}, cookies...)
	if good.Code != http.StatusOK {
		t.Errorf("control: cookie with its origin = %d %s, want 200", good.Code, good.Body)
	}
}

// checkOperatorRateLimit counts what passes the mutation limiter. An unknown
// key is enough: nothing starts.
func checkOperatorRateLimit(t *testing.T, stores storage.ServerStores, svc *operator.Service) {
	t.Helper()
	limited := 0
	e := operatorApp(t, stores, svc, func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			limited++
			return next(c)
		}
	})
	if getOperators(t, e); limited != 0 {
		t.Errorf("GET went through the limiter")
	}
	for i, action := range operatorActions {
		control(t, e, "nope", action, http.StatusNotFound)
		if limited != i+1 {
			t.Errorf("%s: limiter calls = %d, want %d", action, limited, i+1)
		}
	}
}

// holdingClaude is a model that answers only once released.
func holdingClaude(t *testing.T) (requests *atomic.Int32, release func()) {
	t.Helper()
	useClaudeStub(t, http.StatusOK, operatorReply) // the fake key and fallbacks
	requests = &atomic.Int32{}
	gate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
		requests.Add(1)
		<-gate
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, operatorReply)
	}))
	t.Cleanup(srv.Close)
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	return requests, release
}

// [F1224-605] Two presses at once start one run.
func TestOperatorsWiring_ConcurrentRun(t *testing.T) {
	requests, release := holdingClaude(t)
	stores := wiringStores(t)
	seedOperatorWork(t, stores)
	e := operatorApp(t, stores, startOperators(t, stores, nil), passThrough)

	recs := make([]*httptest.ResponseRecorder, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range recs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			recs[i] = operatorRequest(e, http.MethodPost, operatorsPath+"/activity_review/run")
		}()
	}
	close(start)
	wg.Wait()

	codes := []int{recs[0].Code, recs[1].Code}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{http.StatusAccepted, http.StatusConflict}) {
		t.Errorf("codes = %v, want one 202 and one 409", codes)
	}
	for _, rec := range recs {
		if rec.Code == http.StatusConflict && rec.Body.String() != `{"error":"already_running"}`+"\n" {
			t.Errorf("409 = %s", rec.Body)
		}
	}
	release()
	waitRoutes(t, e)
	if n := requests.Load(); n != 1 {
		t.Errorf("model requests = %d, want 1", n)
	}
}

// [F1224-606] Without a model key the operators say so, refuse to run and never
// ask a model; the other controls still work.
func TestOperatorsWiring_NotConfigured(t *testing.T) {
	stub := useClaudeStub(t, http.StatusOK, operatorReply)
	t.Setenv("CLAUDE_API_KEY", "")
	stores := wiringStores(t)
	seedOperatorWork(t, stores)
	clock := newOperatorClock()
	svc := startOperators(t, stores, clock.now)
	e := operatorApp(t, stores, svc, passThrough)

	list, _ := getOperators(t, e)
	if len(list.Operators) != 4 {
		t.Fatalf("operators = %+v", list)
	}
	for _, v := range list.Operators {
		if v.Status != "not_configured" || v.NextRunAt != nil {
			t.Errorf("%s: status %q next %v", v.Key, v.Status, v.NextRunAt)
		}
	}
	for _, action := range []string{"run", "dry-run"} {
		if body := control(t, e, "activity_review", action, http.StatusConflict); body != `{"error":"not_configured"}`+"\n" {
			t.Errorf("%s = %s", action, body)
		}
	}
	control(t, e, "activity_review", "pause", http.StatusOK)
	control(t, e, "activity_review", "resume", http.StatusOK)
	control(t, e, "activity_digest", "disable", http.StatusOK)

	clock.set(time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC)) // Sunday 04:00, every slot passed
	svc.Tick(context.Background())
	waitRoutes(t, e)
	time.Sleep(200 * time.Millisecond) // a request would be on its way
	if n := len(stub.requests()); n != 0 {
		t.Errorf("model requests = %d, want 0", n)
	}
}

// [F1224-604] The scheduler run() wires ticks the operators and no longer has
// the four old jobs.
func TestOperatorsWiring_SchedulerTicks(t *testing.T) {
	useClaudeStub(t, http.StatusOK, operatorReply)
	stores := wiringStores(t)
	jobs := func(aiw aiWiring) map[string]int {
		t.Helper()
		sched, err := wireScheduler(stores, aiw, nil, nil, nil, nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatalf("wireScheduler: %v", err)
		}
		t.Cleanup(sched.Stop)
		out := map[string]int{}
		for _, j := range schedulerJobs(t, sched) {
			out[j.Name()]++
		}
		return out
	}

	aiw := wireAI(stores)
	if aiw.reflector == nil {
		t.Fatal("control: no reflector, the old jobs would be absent anyway")
	}
	aiw.operators = newOperatorService(stores, aiw, nil)
	t.Cleanup(aiw.operators.Shutdown)
	names := jobs(aiw)
	if names["operator-tick"] != 1 {
		t.Errorf("operator-tick = %d, want 1", names["operator-tick"])
	}
	for _, old := range []string{
		"saturday-reflection", "saturday-consolidation",
		"sunday-knowledge-consolidation", "sunday-playbook-promoter",
	} {
		if names[old] != 0 {
			t.Errorf("%s is still registered", old)
		}
	}
	if n := jobs(aiWiring{})["operator-tick"]; n != 0 {
		t.Errorf("without operators: operator-tick = %d, want 0", n)
	}
}

// [F1224-603] One week by hand: every job runs once, at its own slot.
func TestOperatorHandoff_EachSlotRunsOnce(t *testing.T) {
	useClaudeStub(t, http.StatusOK, operatorReply)
	stores := wiringStores(t)
	seedOperatorWork(t, stores)
	clock := newOperatorClock()
	svc := startOperators(t, stores, clock.now)
	list := func() operator.Overview {
		o, err := svc.List(context.Background())
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		return o
	}

	saturday := map[string]int{"reflection-cron": 2, "consolidation-cron": 2}
	knowledgeToo := maps.Clone(saturday)
	knowledgeToo["knowledge-consolidation-cron"] = 2
	all := maps.Clone(knowledgeToo)
	all["playbook-promoter-cron"] = 2
	taipei := time.FixedZone("Asia/Taipei", 8*60*60)
	for _, step := range []struct {
		day, hour, minute int
		want              map[string]int
	}{
		{26, 22, 59, map[string]int{}},
		{26, 23, 0, saturday},
		{26, 23, 1, saturday},
		{27, 0, 59, saturday},
		{27, 1, 0, knowledgeToo},
		{27, 2, 59, knowledgeToo},
		{27, 3, 0, all},
		{27, 3, 1, all},
	} {
		clock.set(time.Date(2026, 12, step.day, step.hour, step.minute, 0, 0, taipei))
		svc.Tick(context.Background())
		waitOperators(t, list)
		if got := pendingProposals(t, stores); !maps.Equal(got, step.want) {
			t.Errorf("%d %02d:%02d: proposals = %v, want %v", step.day, step.hour, step.minute, got, step.want)
		}
	}
}

// operatorState is the stored state of one operator.
func operatorState(t *testing.T, stores storage.ServerStores, key string) operator.State {
	t.Helper()
	var store operator.Store
	if pool := stores.PgxPool(); pool != nil {
		store = operator.NewPGStore(pool, stores.WorkspaceID())
	} else {
		store = wbtsqlite.NewOperatorStore(stores.SqliteDB(), stores.WorkspaceID())
	}
	recs, err := store.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	i := slices.IndexFunc(recs, func(r operator.Record) bool { return r.Key == key })
	if i < 0 {
		t.Fatalf("no state of %s", key)
	}
	return recs[i].State
}

// dryRun seeds the stores, dry-runs activity_review and returns it as read back.
func dryRun(t *testing.T, stores storage.ServerStores) (operator.View, string) {
	t.Helper()
	const key = "activity_review"
	e := operatorApp(t, stores, startOperators(t, stores, nil), passThrough)
	control(t, e, key, "dry-run", http.StatusAccepted)
	view := operatorView(t, waitRoutes(t, e), key)
	_, body := getOperators(t, e)
	checkOperatorKeys(t, body)
	return view, body
}

// [F1224-607] A dry run asks the model and costs money, and changes nothing but
// its own preview.
func TestOperatorDryRun_WritesNothing(t *testing.T) {
	for name, open := range runsBackends {
		t.Run(name, func(t *testing.T) {
			useClaudeStub(t, http.StatusOK, operatorReply)
			stores := open(t)
			seedOperatorWork(t, stores)
			dryRunOnlyPreviews(t, stores)
		})
		t.Run(name+" model error", func(t *testing.T) {
			useClaudeStub(t, http.StatusInternalServerError, `{"type":"error","error":{"type":"api_error","message":"x"}}`)
			stores := open(t)
			seedOperatorWork(t, stores)
			view, body := dryRun(t, stores)
			if d := view.DryRun; d == nil || d.Outcome != operator.OutcomeFailed || d.ErrorCode != "model_error" ||
				!strings.Contains(body, `"items":[]`) {
				t.Errorf("dry_run = %+v in %s", view.DryRun, body)
			}
		})
	}
}

func dryRunOnlyPreviews(t *testing.T, stores storage.ServerStores) {
	t.Helper()
	const key = "activity_review"
	// Synced first, so the state read here is the one the dry run finds.
	newOperatorService(stores, wireAI(stores), nil).Shutdown()
	before, proposals := operatorState(t, stores, key), proposalCount(t, stores)
	runs, _ := runRows(t, stores)

	view, _ := dryRun(t, stores)
	want := []operator.PreviewItem{
		{Type: "knowledge", Title: "OP-TITLE-1", Content: "OP-CONTENT-1"},
		{Type: "knowledge", Title: "OP-TITLE-2", Content: "OP-CONTENT-2"},
	}
	if d := view.DryRun; d == nil || d.Outcome != operator.OutcomeSucceeded || d.CostMicroUSD != 200 ||
		!slices.Equal(d.Items, want) {
		t.Errorf("dry_run = %+v", view.DryRun)
	}
	if view.TodaySpentMicroUSD != 200 || view.LastRun != nil {
		t.Errorf("today %d last_run %+v", view.TodaySpentMicroUSD, view.LastRun)
	}
	after := operatorState(t, stores, key)
	if !slices.Equal(after.Cursor, before.Cursor) || after.FailureStreak != before.FailureStreak ||
		!after.NextRunAt.Equal(*before.NextRunAt) || after.Lifecycle != before.Lifecycle ||
		after.LastFinishedAt != nil || after.LastOutcome != before.LastOutcome {
		t.Errorf("state changed:\nbefore %+v\nafter  %+v", before, after)
	}
	if got := proposalCount(t, stores); got != proposals {
		t.Errorf("pending proposals = %d, want %d", got, proposals)
	}
	if got, _ := runRows(t, stores); got != runs+1 {
		t.Errorf("runs = %d, want %d", got, runs+1)
	}
}

// [F1224-608] A run of an operator is on the run history page, with what it
// cost and wrote and none of the text.
func TestRuntimeRecord_OperatorRunListed(t *testing.T) {
	for name, open := range runsBackends {
		t.Run(name, func(t *testing.T) {
			useClaudeStub(t, http.StatusOK, operatorReply)
			stores := open(t)
			seedOperatorWork(t, stores)
			operatorRunListed(t, stores)
		})
	}
}

func operatorRunListed(t *testing.T, stores storage.ServerStores) {
	t.Helper()
	const key = "activity_review"
	e := operatorApp(t, stores, startOperators(t, stores, nil), passThrough)
	control(t, e, key, "run", http.StatusAccepted)
	last := operatorView(t, waitRoutes(t, e), key).LastRun
	if last == nil || last.RunID == nil {
		t.Fatalf("last_run = %+v", last)
	}

	page, body := getRunPage(t, e, "", "")
	if len(page.Runs) != 1 {
		t.Fatalf("runs = %s", body)
	}
	got := page.Runs[0]
	if got.ID != *last.RunID || got.TriggerType != "operator" || got.Status != string(wbtruntime.StatusCompleted) {
		t.Errorf("run = %s", body)
	}
	propose := wbtruntime.RunAction{Capability: "propose_knowledge", Status: "executed"}
	if got.StepCount != 1 || !slices.Equal(got.Models, []string{"claude-haiku-5-5"}) ||
		got.CostMicroUSD != 200 || !got.CostComplete ||
		!slices.Equal(got.Actions, []wbtruntime.RunAction{propose, propose}) {
		t.Errorf("run = %s", body)
	}
	for _, mark := range []string{"OP-TITLE", "OP-CONTENT", "OP-ACT", "OP-DECISION"} {
		if strings.Contains(body, mark) {
			t.Errorf("the response repeats %s: %s", mark, body)
		}
	}
	if _, n := runRows(t, stores); n != 1 {
		t.Errorf("runs with an operator_id = %d, want 1", n)
	}
}

const (
	operatorsAssignStmt = "aiw.operators = newOperatorService(stores, aiw, nil)"
	operatorsRouteStmt  = "registerOperatorRoutes(api, " +
		"handler.NewOperatorHandler(aiw.operators), mutationRL)"
	operatorsShutdownStmt = "defer aiw.operators.Shutdown()"
)

// checkOperatorsWiring reports what is wrong with how func run of src builds,
// mounts and shuts down the operators. aiWiring is passed by value, so the
// service must be set before anything takes it, or the scheduler gets nil and
// silently registers no tick. The Shutdown is deferred between the close of the
// stores and the stop of the scheduler, so it runs after the stop and before
// the close.
func checkOperatorsWiring(src string) ([]string, error) {
	top, err := runStatements(src)
	if err != nil {
		return nil, err
	}
	return operatorsOrderProblems(top), nil
}

// runStatements is the top level statements of func run of src, as printed.
func runStatements(src string) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "main.go", src, 0)
	if err != nil {
		return nil, err
	}
	var top []string
	if fn := findFuncDecl(file, "run"); fn != nil {
		for _, stmt := range fn.Body.List {
			var b strings.Builder
			if err := printer.Fprint(&b, fset, stmt); err != nil {
				return nil, err
			}
			top = append(top, b.String())
		}
	}
	return top, nil
}

func operatorsOrderProblems(top []string) []string {
	index := func(prefix string) int {
		return slices.IndexFunc(top, func(s string) bool { return strings.HasPrefix(s, prefix) })
	}
	start, logged := index("if err := e.Start("), index("aiw.chain.LogStartup()")
	wired, stop := index("sched, err := wireScheduler("), index("defer sched.Stop()")
	closed := slices.IndexFunc(top, func(s string) bool {
		return strings.HasPrefix(s, "defer func()") && strings.Contains(s, "stores.Close()")
	})
	if start < 0 || logged < 0 || wired < 0 || stop < 0 || closed < 0 {
		return []string{"run lacks a statement the check is anchored on"}
	}
	var problems []string
	at := map[string]int{}
	for _, want := range []string{operatorsAssignStmt, operatorsRouteStmt, operatorsShutdownStmt} {
		i := slices.Index(top, want)
		if i < 0 || slices.Index(top[i+1:], want) >= 0 || i > start {
			problems = append(problems, "run must have exactly once before e.Start: "+want)
			continue
		}
		at[want] = i
	}
	if len(problems) != 0 {
		return problems
	}
	return relativeOrderProblems(at, logged, wired, closed, stop)
}

// relativeOrderProblems holds the three statements against their neighbours.
func relativeOrderProblems(at map[string]int, logged, wired, closed, stop int) []string {
	var problems []string
	assign, route, shutdown := at[operatorsAssignStmt], at[operatorsRouteStmt], at[operatorsShutdownStmt]
	if assign < logged || assign > route || assign > shutdown || assign > wired {
		problems = append(problems, "the service must be set after LogStartup and before it is used")
	}
	if shutdown < closed || shutdown > stop {
		problems = append(problems, "Shutdown must be deferred after the stores and before sched.Stop")
	}
	return problems
}

// [F1224-604] run() builds the service, mounts the routes and shuts it down in
// the right order.
func TestOperatorsWiring_RunMounts(t *testing.T) {
	raw, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	src := string(raw)
	if problems, err := checkOperatorsWiring(src); err != nil || len(problems) != 0 {
		t.Fatalf("problems = %v err = %v", problems, err)
	}

	swap := func(s, old, repl string) string {
		t.Helper()
		out := strings.Replace(s, old, repl, 1)
		if out == s {
			t.Fatalf("replacing %q did not apply -- test is stale", old)
		}
		return out
	}
	// move takes stmt out and puts it on the line after anchor.
	move := func(stmt, anchor string) string {
		t.Helper()
		return swap(swap(src, "\t"+stmt+"\n", ""), anchor, anchor+"\t"+stmt+"\n")
	}
	for name, bad := range map[string]string{
		"no service":  swap(src, operatorsAssignStmt, ""),
		"no routes":   swap(src, operatorsRouteStmt, ""),
		"no shutdown": swap(src, operatorsShutdownStmt, ""),
		"on the root": swap(src, operatorsRouteStmt,
			strings.Replace(operatorsRouteStmt, "(api,", `(e.Group("/api"),`, 1)),
		"no limiter": swap(src, operatorsRouteStmt,
			strings.Replace(operatorsRouteStmt, "mutationRL)", "nil)", 1)),
		"shutdown late":   move(operatorsShutdownStmt, "\tdefer sched.Stop()\n"),
		"after scheduler": move(operatorsAssignStmt, "\tdefer sched.Stop()\n"),
		"after routes":    move(operatorsAssignStmt, "\t"+operatorsRouteStmt+"\n"),
	} {
		got, err := checkOperatorsWiring(bad)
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
