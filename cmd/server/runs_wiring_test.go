package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/trace"
)

// seedRun is one finished run as a test writes it.
func seedRun(t *testing.T, stores storage.ServerStores, r wbtruntime.Run) {
	t.Helper()
	store := newRunStore(stores)
	if store == nil {
		t.Fatal("no run store on this backend")
	}
	r.Trigger = wbtruntime.Trigger{Type: "user_intent", Ref: "ref"}
	r.Principal = wbtruntime.Principal{Kind: "human", ID: "web"}
	if err := store.PersistRun(context.Background(), r); err != nil {
		t.Fatalf("PersistRun: %v", err)
	}
}

// leftIDs reads the one id column of a SQLite query.
func leftIDs(t *testing.T, stores storage.ServerStores, q string) []string {
	t.Helper()
	rows, err := stores.SqliteDB().SqlConn().QueryContext(context.Background(), q)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

// [F1224-569] wireScheduler registers the run prune on SQLite too, and running
// it deletes a run and its trace only after 30 days.
func TestRunHistoryPruner_SQLite(t *testing.T) {
	stores := wiringStores(t)
	old, young := uuid.New(), uuid.New()
	for id, days := range map[uuid.UUID]int{old: 31, young: 29} {
		at := time.Now().UTC().AddDate(0, 0, -days)
		seedRun(t, stores, wbtruntime.Run{ID: id, Status: wbtruntime.StatusCompleted, StartedAt: at})
		if err := newRunStore(stores).InsertSpans(context.Background(), []trace.Span{
			{ID: uuid.New(), RunID: id, Type: trace.SpanTrigger, StartedAt: at, FinishedAt: at},
		}); err != nil {
			t.Fatalf("InsertSpans: %v", err)
		}
	}
	runs := func() []string { return leftIDs(t, stores, `SELECT id FROM runtime_runs`) }
	runPrunerJob(t, stores, "daily-runtime_run_sqlite-prune", func() bool {
		return !slices.Contains(runs(), old.String())
	})
	want := []string{young.String()}
	if got := runs(); !slices.Equal(got, want) {
		t.Errorf("runs left = %v, want %v", got, want)
	}
	if got := leftIDs(t, stores, `SELECT run_id FROM trace_spans`); !slices.Equal(got, want) {
		t.Errorf("spans left of = %v, want %v", got, want)
	}
}

const runsPath = "/api/runtime/runs"

// runsBackends opens both backends with a workspace configured: without one a
// wrong workspace condition could not be seen.
var runsBackends = map[string]func(*testing.T) storage.ServerStores{
	"sqlite": func(t *testing.T) storage.ServerStores {
		t.Helper()
		t.Setenv("WORKSPACE_ID", uuid.NewString())
		return wiringStores(t)
	},
	"postgres": postgresWiringStores,
}

// runsServer is the run history route behind the api group run() builds.
func runsServer(t *testing.T, stores storage.ServerStores) *echo.Echo {
	t.Helper()
	e := echo.New()
	sessions := stores.WebSession()
	api := e.Group("/api", apimw.APIKeyMiddleware(approvalKey, sessions, wiringOrigin, nil))
	registerSessionRoutes(e, api, handler.NewAuthSessionHandler(approvalKey, sessions, nil), passThrough)
	registerRunRoutes(api, newRunHandler(stores))
	return e
}

// getRunPage is one page of the history and the body it came in.
func getRunPage(t *testing.T, e *echo.Echo, filter, cursor string) (wbtruntime.RunPage, string) {
	t.Helper()
	query := url.Values{"filter": {filter}, "cursor": {cursor}}
	rec := personaRequest(e, http.MethodGet, runsPath+"?"+query.Encode(), "",
		map[string]string{"X-API-Key": approvalKey})
	var page wbtruntime.RunPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("GET %s = %d %s", runsPath, rec.Code, rec.Body)
	}
	return page, rec.Body.String()
}

// walkRuns follows next_cursor from a page to the end and returns the ids of
// every page.
func walkRuns(t *testing.T, e *echo.Echo, filter string, page wbtruntime.RunPage) [][]uuid.UUID {
	t.Helper()
	var out [][]uuid.UUID
	for range 10 {
		var ids []uuid.UUID
		for _, r := range page.Runs {
			ids = append(ids, r.ID)
		}
		out = append(out, ids)
		if page.NextCursor == "" {
			return out
		}
		page, _ = getRunPage(t, e, filter, page.NextCursor)
	}
	t.Fatal("the pages never end")
	return nil
}

// sortIDs orders ids by their bytes, the order of their text form.
func sortIDs(ids []uuid.UUID) []uuid.UUID {
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	return ids
}

// seedPagedRuns writes 45 runs of mine, about half with no workspace and every
// other one failed, plus one of another workspace. It returns the ids of mine
// newest first; the 19th to 21st share a time and are written by ascending id.
func seedPagedRuns(t *testing.T, stores storage.ServerStores, mine *uuid.UUID, base time.Time) []uuid.UUID {
	t.Helper()
	ids := make([]uuid.UUID, 45)
	for i := range ids {
		ids[i] = uuid.New()
	}
	sortIDs(ids[18:21])
	for i, id := range ids {
		at, ws, status := i, mine, wbtruntime.StatusCompleted
		if i >= 18 && i <= 20 {
			at = 18
		}
		if i/2%2 == 0 {
			ws = nil
		}
		if i%2 == 0 {
			status = wbtruntime.StatusFailed
		}
		seedRun(t, stores, wbtruntime.Run{
			ID: id, WorkspaceID: ws, Status: status, StartedAt: base.Add(-time.Duration(at) * time.Second),
		})
	}
	other := uuid.New()
	seedRun(t, stores, wbtruntime.Run{
		ID: uuid.New(), WorkspaceID: &other, Status: wbtruntime.StatusFailed, StartedAt: base.Add(-5 * time.Second),
	})
	slices.Reverse(ids[18:21])
	return ids
}

// [F1224-565] 45 runs, three of them at one instant across the page break, come
// back newest first in pages of 20, on both backends.
func TestRunsWiring_ListsNewestFirst(t *testing.T) {
	for name, open := range runsBackends {
		t.Run(name, func(t *testing.T) {
			stores := open(t)
			mine := stores.WorkspaceID()
			if mine == nil {
				t.Fatal("no workspace configured")
			}
			base := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
			want := seedPagedRuns(t, stores, mine, base)
			e := runsServer(t, stores)

			first, _ := getRunPage(t, e, "", "")
			seedRun(t, stores, wbtruntime.Run{
				ID: uuid.New(), WorkspaceID: mine, Status: wbtruntime.StatusCompleted, StartedAt: base.Add(time.Minute),
			})
			pages := walkRuns(t, e, "", first)
			if len(pages) != 3 || len(pages[0]) != 20 || len(pages[1]) != 20 || len(pages[2]) != 5 {
				t.Fatalf("pages = %d, want 20, 20 and 5", len(pages))
			}
			if got := slices.Concat(pages...); !slices.Equal(got, want) {
				t.Errorf("order = %v\nwant %v", got, want)
			}

			failed, _ := getRunPage(t, e, "failed", "")
			pages = walkRuns(t, e, "failed", failed)
			if len(pages) != 2 || len(pages[0]) != 20 || len(pages[1]) != 3 {
				t.Errorf("failed pages = %v, want 20 and 3", pages)
			}
		})
	}
}

// seedAction writes one create_task audit row of run.
func seedAction(t *testing.T, stores storage.ServerStores, run uuid.UUID, status capability.Status) uuid.UUID {
	t.Helper()
	var actions capability.ActionStore
	if pool := stores.PgxPool(); pool != nil {
		actions = capability.NewPGActionStore(pool)
	} else {
		actions = wbtsqlite.NewRuntimeActionStore(stores.SqliteDB())
	}
	id := uuid.New()
	if err := actions.Create(context.Background(), capability.Action{
		ID: id, RunID: run, Capability: "create_task", CapabilityVersion: "1",
		EffectClass: policy.EffectWriteReversible, Status: status, StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("Create action: %v", err)
	}
	return id
}

// seedProposal puts an awaiting proposal on the action, expiring in an hour.
func seedProposal(t *testing.T, stores storage.ServerStores, action uuid.UUID) {
	t.Helper()
	now := time.Now().UTC()
	if err := newApprovalLedger(stores).Propose(context.Background(), capability.NewApproval{
		ActionID: action, Capability: "create_task", CapabilityVersion: "1", ArgsJSON: []byte(`{"title":"x"}`),
		Binding: policy.ApprovalBinding{
			Capability: "create_task", CapabilityVersion: "1", TargetHash: "sha256:" + action.String(),
			PrincipalKind: policy.KindHuman, PrincipalID: "web",
		},
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("Propose: %v", err)
	}
}

// expireProposal moves the expiry of the proposal to an hour ago.
func expireProposal(t *testing.T, stores storage.ServerStores, action uuid.UUID) {
	t.Helper()
	ctx, at := context.Background(), time.Now().UTC().Add(-time.Hour)
	var err error
	if pool := stores.PgxPool(); pool != nil {
		_, err = pool.Exec(ctx, `UPDATE action_approval_requests SET expires_at = $1 WHERE action_id = $2`, at, action)
	} else {
		_, err = stores.SqliteDB().SqlConn().ExecContext(ctx,
			`UPDATE action_approval_requests SET expires_at = ? WHERE action_id = ?`,
			at.Format("2006-01-02T15:04:05.000Z07:00"), action.String())
	}
	if err != nil {
		t.Fatalf("expire: %v", err)
	}
}

// [F1224-568] Each filter returns exactly its runs, on both backends.
func TestRunsWiring_Filters(t *testing.T) {
	for name, open := range runsBackends {
		t.Run(name, func(t *testing.T) {
			stores := open(t)
			seed := func(status wbtruntime.Status) uuid.UUID {
				id := uuid.New()
				seedRun(t, stores, wbtruntime.Run{ID: id, Status: status, StartedAt: time.Now().UTC()})
				return id
			}
			done, failed := seed(wbtruntime.StatusCompleted), seed(wbtruntime.StatusFailed)
			stopped, denied := seed(wbtruntime.StatusCancelled), seed(wbtruntime.StatusCompleted)
			seedAction(t, stores, denied, capability.StatusDenied)
			waiting, expired := seed(wbtruntime.StatusCompleted), seed(wbtruntime.StatusCompleted)
			seedProposal(t, stores, seedAction(t, stores, waiting, capability.StatusPending))
			old := seedAction(t, stores, expired, capability.StatusPending)
			seedProposal(t, stores, old)
			expireProposal(t, stores, old)
			failedAfter := seed(wbtruntime.StatusFailed)
			seedAction(t, stores, failedAfter, capability.StatusExecuted)

			e := runsServer(t, stores)
			for filter, want := range map[string][]uuid.UUID{
				"":         {done, failed, stopped, denied, waiting, expired, failedAfter},
				"failed":   {failed, failedAfter},
				"denied":   {denied},
				"awaiting": {waiting},
			} {
				page, body := getRunPage(t, e, filter, "")
				got := slices.Concat(walkRuns(t, e, filter, page)...)
				if !slices.Equal(sortIDs(got), sortIDs(want)) {
					t.Errorf("filter %q = %v, want %v\n%s", filter, got, want, body)
				}
			}
		})
	}
}

// historyCand is the model of three sentences: an answer, a read before the
// answer and a proposed task, each call using 1000 and 200 tokens.
type historyCand struct{}

func (historyCand) Name() string  { return "history" }
func (historyCand) Model() string { return "claude-haiku-5-5" }
func (historyCand) Capabilities() llm.Capabilities {
	return llm.Capabilities{Text: true, ToolCalling: true}
}

func (c historyCand) Generate(_ context.Context, req llm.GenerateRequest) (llm.GenerateResult, error) {
	res := llm.GenerateResult{
		Provider: c.Name(), Model: c.Model(), StopReason: "stop", Text: "MARK-ANSWER",
		Usage: llm.Usage{InputTokens: 1000, OutputTokens: 200},
	}
	call := func(name, args string) {
		res.Text, res.ToolCalls = "", []llm.ToolCallResult{{ID: "t1", Name: name, Input: json.RawMessage(args)}}
	}
	switch {
	case strings.HasSuffix(req.User, "Current message: MARK-SAY look up"):
		if !strings.Contains(req.User, "- [list_recent_decisions executed] ") {
			call("list_recent_decisions", `{}`)
		}
	case strings.HasSuffix(req.User, "Current message: MARK-SAY add"):
		call("create_task", `{"title":"MARK-TITLE"}`)
	}
	return res, nil
}

// checkRunKeys fails on a key of the response that the contract does not name.
func checkRunKeys(t *testing.T, body string) {
	t.Helper()
	var top map[string]json.RawMessage
	var runs []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &top); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := json.Unmarshal(top["runs"], &runs); err != nil {
		t.Fatalf("decode runs: %v", err)
	}
	check := func(level string, got map[string]json.RawMessage, allowed string) {
		for key := range got {
			if !slices.Contains(strings.Fields(allowed), key) {
				t.Errorf("%s has the key %q, not in the contract", level, key)
			}
		}
	}
	check("page", top, "runs next_cursor")
	for _, run := range runs {
		check("run", run, "id trigger_type status finish_reason error_code started_at step_count models "+
			"cost_micro_usd cost_complete actions steps")
		for level, allowed := range map[string]string{
			"actions": "capability status error_code approval",
			"steps":   "type duration_ms turn status model capability finish_reason error_code",
		} {
			var entries []map[string]json.RawMessage
			if err := json.Unmarshal(run[level], &entries); err != nil {
				t.Fatalf("decode %s: %v", level, err)
			}
			for _, entry := range entries {
				check(level, entry, allowed)
			}
		}
	}
}

// stepKinds is the type and turn of every step.
func stepKinds(r wbtruntime.RunSummary) string {
	var out []string
	for _, s := range r.Steps {
		out = append(out, fmt.Sprintf("%s:%d", s.Type, s.Turn))
	}
	return strings.Join(out, " ")
}

// [F1224-566] [F1224-567] [F1224-569] Three real conversations are listed with
// what they did and what they cost, and none of what was said.
func TestRunsWiring_RealRunShows(t *testing.T) {
	for name, open := range runsBackends {
		t.Run(name, func(t *testing.T) { realRunShows(t, open(t)) })
	}
}

func realRunShows(t *testing.T, stores storage.ServerStores) {
	t.Helper()
	before := time.Now().UTC().Truncate(time.Millisecond)
	a := newRealApp(t, stores, []llm.GenerateClient{historyCand{}})
	cookie := a.login(t)
	conn, status := a.dial(t, cookie)
	if conn == nil {
		t.Fatalf("dial: %d", status)
	}
	for _, text := range []string{"MARK-SAY hello", "MARK-SAY look up", "MARK-SAY add"} {
		say(t, conn, text)
	}
	e := runsServer(t, stores)
	page, body := getRunPage(t, e, "", "")
	checkRunKeys(t, body)
	if strings.Contains(body, "MARK-") {
		t.Errorf("the response repeats conversation text: %s", body)
	}
	if len(page.Runs) != 3 {
		t.Fatalf("runs = %d, want 3: %s", len(page.Runs), body)
	}
	checkRealRuns(t, page, body, before)
	approveAndReread(t, a, cookie, e)
}

// checkRealRuns holds each of the three runs, told apart by its steps, against
// what it did and cost.
func checkRealRuns(t *testing.T, page wbtruntime.RunPage, body string, before time.Time) {
	t.Helper()
	const (
		plain = "trigger:0 context_compile:0 model_call:1 result:0"
		read  = "trigger:0 context_compile:0 model_call:1 capability:1 model_call:2 result:0"
		write = "trigger:0 context_compile:0 model_call:1 capability:1 result:0"
	)
	wants := map[string]struct {
		steps   int
		cost    int64
		actions []wbtruntime.RunAction
	}{
		plain: {1, 200, []wbtruntime.RunAction{}},
		read:  {2, 400, []wbtruntime.RunAction{{Capability: "list_recent_decisions", Status: "executed"}}},
		write: {1, 200, []wbtruntime.RunAction{{Capability: "create_task", Status: "pending", Approval: "awaiting"}}},
	}
	for _, got := range page.Runs {
		kinds := stepKinds(got)
		want, ok := wants[kinds]
		if !ok {
			t.Errorf("unexpected steps %q in %s", kinds, body)
			continue
		}
		delete(wants, kinds)
		if got.StepCount != want.steps || got.CostMicroUSD != want.cost || !got.CostComplete ||
			!slices.Equal(got.Actions, want.actions) || !slices.Equal(got.Models, []string{"claude-haiku-5-5"}) {
			t.Errorf("%s: %d steps %d complete %v %v %+v, want %+v", kinds, got.StepCount, got.CostMicroUSD,
				got.CostComplete, got.Models, got.Actions, want)
		}
		wantFinish := "stop"
		if kinds == write {
			wantFinish = "approval_required"
		}
		checkRunOutcome(t, got, wantFinish, before)
	}
}

// checkRunOutcome holds how a completed run says it ended.
func checkRunOutcome(t *testing.T, got wbtruntime.RunSummary, wantFinish string, before time.Time) {
	t.Helper()
	done := string(wbtruntime.StatusCompleted)
	if got.TriggerType != "user_intent" || got.Status != done ||
		got.ErrorCode != "" || got.FinishReason != wantFinish ||
		got.StartedAt.Before(before) || got.StartedAt.After(time.Now()) {
		t.Errorf("trigger %q status %q finish %q error %q at %v", got.TriggerType,
			got.Status, got.FinishReason, got.ErrorCode, got.StartedAt)
	}
	last := got.Steps[len(got.Steps)-1]
	if last.Status != done || last.FinishReason != wantFinish || got.Steps[2].Model != "claude-haiku-5-5" {
		t.Errorf("steps %+v", got.Steps)
	}
}

// approveAndReread approves the waiting proposal and reads the history again.
func approveAndReread(t *testing.T, a *realApp, cookie string, e *echo.Echo) {
	t.Helper()
	cards := a.listed(t, cookie)
	if len(cards) != 1 {
		t.Fatalf("cards = %+v", cards)
	}
	if code, out := a.send(t, browser(cookie), http.MethodPost, approvePath(cards[0].ID),
		hashBody(cards[0])); code != http.StatusOK {
		t.Fatalf("approve = %d %s", code, out)
	}
	page, body := getRunPage(t, e, "", "")
	approved := []wbtruntime.RunAction{{Capability: "create_task", Status: "executed", Approval: "executed"}}
	if !slices.ContainsFunc(page.Runs, func(r wbtruntime.RunSummary) bool { return slices.Equal(r.Actions, approved) }) {
		t.Errorf("no run shows the approved action: %s", body)
	}
	if _, body = getRunPage(t, e, "awaiting", ""); body != `{"runs":[]}`+"\n" {
		t.Errorf("awaiting after approval = %s", body)
	}
}

// [F1224-568] The history needs a credential.
func TestRunsRoute_RequiresAuth(t *testing.T) {
	e := runsServer(t, wiringStores(t))
	key := map[string]string{"X-API-Key": approvalKey}
	if rec := personaRequest(e, http.MethodGet, runsPath, "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("without credential = %d, want 401", rec.Code)
	}
	if rec := personaRequest(e, http.MethodGet, runsPath, "", key); rec.Code != http.StatusOK {
		t.Errorf("with the key = %d %s", rec.Code, rec.Body)
	}
	login := personaRequest(e, http.MethodPost, "/api/session", "", key)
	cookies := login.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("login = %d %s, no cookie", login.Code, login.Body)
	}
	if rec := personaRequest(e, http.MethodGet, runsPath, "", nil, cookies...); rec.Code != http.StatusOK {
		t.Errorf("with the cookie = %d %s", rec.Code, rec.Body)
	}
}

const runsMountCall = "registerRunRoutes(api, newRunHandler(stores))"

// checkRunsWiring reports what is wrong with how func run of src mounts the run
// history: the statement once, verbatim, before the server starts.
func checkRunsWiring(src string) ([]string, error) {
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
	start := slices.IndexFunc(top, func(s string) bool { return strings.HasPrefix(s, "if err := e.Start(") })
	at := slices.Index(top, runsMountCall)
	switch {
	case start < 0:
		return []string{"run does not start the server"}, nil
	case at < 0 || slices.Index(top[at+1:], runsMountCall) >= 0:
		return []string{"run must have exactly once: " + runsMountCall}, nil
	case at > start:
		return []string{"must be before e.Start: " + runsMountCall}, nil
	}
	return nil, nil
}

// [F1224-568] run() serves the run history behind the api group.
func TestRunsWiring_RunMounts(t *testing.T) {
	raw, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	src := string(raw)
	if problems, err := checkRunsWiring(src); err != nil || len(problems) != 0 {
		t.Fatalf("problems = %v err = %v", problems, err)
	}
	onRoot := strings.Replace(runsMountCall, "(api,", `(e.Group("/api"),`, 1)
	for name, bad := range map[string]string{
		"no run route": strings.Replace(src, runsMountCall, "", 1),
		"on the root":  strings.Replace(src, runsMountCall, onRoot, 1),
	} {
		if bad == src {
			t.Fatalf("%s: replacement did not apply -- test is stale", name)
		}
		got, err := checkRunsWiring(bad)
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
