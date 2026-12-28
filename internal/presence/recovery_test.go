package presence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/Wayne997035/wayneblacktea/v3/internal/presence/store"
	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
)

func openStore(t *testing.T, path string) store.Store {
	t.Helper()
	db, err := sqlite.Open(context.Background(), path, "")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return sqlite.NewPresenceSessionStore(db)
}

func newStore(t *testing.T) store.Store {
	t.Helper()
	return openStore(t, filepath.Join(t.TempDir(), "presence.db"))
}

// hookStore runs a hook before each call of the wrapped store; a hook error is
// the result of the call.
type hookStore struct {
	store.Store

	mu                    sync.Mutex
	get, upsert, deleteFn func(context.Context) error
}

func (h *hookStore) set(get, upsert, del func(context.Context) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.get, h.upsert, h.deleteFn = get, upsert, del
}

func (h *hookStore) run(ctx context.Context, pick func() func(context.Context) error) error {
	h.mu.Lock()
	fn := pick()
	h.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx)
}

func (h *hookStore) Get(ctx context.Context, ws *uuid.UUID, id uuid.UUID) (store.Record, bool, error) {
	if err := h.run(ctx, func() func(context.Context) error { return h.get }); err != nil {
		return store.Record{}, false, err
	}
	return h.Store.Get(ctx, ws, id)
}

func (h *hookStore) Upsert(ctx context.Context, ws *uuid.UUID, r store.Record) error {
	if err := h.run(ctx, func() func(context.Context) error { return h.upsert }); err != nil {
		return err
	}
	return h.Store.Upsert(ctx, ws, r)
}

func (h *hookStore) Delete(ctx context.Context, ws *uuid.UUID, id uuid.UUID) error {
	if err := h.run(ctx, func() func(context.Context) error { return h.deleteFn }); err != nil {
		return err
	}
	return h.Store.Delete(ctx, ws, id)
}

// delay waits d, or less if the call's context ends.
func delay(d time.Duration) func(context.Context) error {
	return func(ctx context.Context) error {
		select {
		case <-time.After(d):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// gate blocks every call until release is closed and reports the first one.
func gate() (hook func(context.Context) error, entered, release chan struct{}) {
	entered, release = make(chan struct{}, 16), make(chan struct{})
	return func(ctx context.Context) error {
		entered <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, entered, release
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func captureLog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

type created struct {
	ID      string `json:"id"`
	Resumed bool   `json:"resumed"`
	Error   string `json:"error"`
}

// post sends POST /presence/sessions with body.
func (e *testEnv) post(body string) (int, created) {
	e.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		e.srv.URL+"/api/presence/sessions", strings.NewReader(body))
	if err != nil {
		e.t.Errorf("new request: %v", err)
		return 0, created{}
	}
	req.Header = apiKeyHeader()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		e.t.Errorf("post: %v", err)
		return 0, created{}
	}
	defer func() { _ = resp.Body.Close() }()
	var out created
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func resumeBody(id string) string { return fmt.Sprintf(`{"resume_id":%q}`, id) }

// connect dials session id and returns the frames up to the first READY.
func (e *testEnv) connect(id, clientID string) (*websocket.Conn, []rframe) {
	e.t.Helper()
	path := id
	h := apiKeyHeader()
	h.Set("Origin", testOrigin)
	url := "ws" + strings.TrimPrefix(e.srv.URL, "http") + "/api/presence/sessions/" + path + "/control"
	if clientID != "" {
		url += "?client_id=" + clientID
	}
	conn, resp, err := websocket.DefaultDialer.Dial(url, h)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		e.t.Fatalf("dial: %v", err)
	}
	e.t.Cleanup(func() { _ = conn.Close() })
	var frames []rframe
	for range 5 {
		f := readFrame(e.t, conn)
		frames = append(frames, f)
		if f.Type == frameState && f.state() == StateReady {
			return conn, frames
		}
	}
	e.t.Fatalf("no READY: %+v", frames)
	return nil, nil
}

func (e *testEnv) session(id string) (*Session, bool) { return e.hub.reg.get(uuid.MustParse(id)) }

// leave closes conn and waits until the session is torn down.
func (e *testEnv) leave(conn *websocket.Conn, id string) {
	e.t.Helper()
	_ = conn.Close()
	waitFor(e.t, "teardown", func() bool { _, ok := e.session(id); return !ok })
}

// resume posts resume_id and requires the same session back.
func (e *testEnv) resume(id string) (*websocket.Conn, []rframe) {
	e.t.Helper()
	code, got := e.post(resumeBody(id))
	if code != http.StatusCreated || got.ID != id || !got.Resumed {
		e.t.Fatalf("resume = %d %+v, want 201 %s resumed", code, got, id)
	}
	return e.connect(id, "")
}

// chat starts a session and asks each question.
func (e *testEnv) chat(questions ...string) (*websocket.Conn, string) {
	e.t.Helper()
	conn, id := e.mustConnect()
	for _, q := range questions {
		ask(e.t, conn, q)
	}
	return conn, id
}

func row(t *testing.T, st store.Store, id string) (store.Record, bool) {
	t.Helper()
	r, ok, err := st.Get(context.Background(), nil, uuid.MustParse(id))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	return r, ok
}

func seed(t *testing.T, st store.Store, ws *uuid.UUID, age time.Duration) string {
	t.Helper()
	id := uuid.New()
	err := st.Upsert(context.Background(), ws, store.Record{
		ID: id, LastSeq: 5, Turns: []store.Turn{{User: "seeded q", Assistant: "seeded a"}},
		UpdatedAt: time.Now().Add(-age),
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	return id.String()
}

func summaryOf(t *testing.T, frames []rframe) []any {
	t.Helper()
	i := slices.IndexFunc(frames, func(f rframe) bool { return f.Type == frameContext })
	if i < 0 {
		t.Fatalf("no context.updated in %+v", frames)
	}
	out, _ := frames[i].Payload["summary"].([]any)
	return out
}

func recording(prefix string) *recorder {
	return &recorder{fn: answersWith(prefix, "claude-haiku-5-5")}
}

// [F1224-421] The row is written before the result is sent.
func TestPresenceSession_CheckpointBeforeResult(t *testing.T) {
	st := &hookStore{Store: newStore(t)}
	hook, entered, release := gate()
	st.set(nil, hook, nil)
	env := newEnv(t, Config{Store: st, Starter: recording("a")})
	conn, _ := env.mustConnect()
	sendText(t, conn, "q1")
	readFrame(t, conn) // REASONING

	frames := make(chan rframe, 8)
	go func() {
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				close(frames)
				return
			}
			var f rframe
			_ = json.Unmarshal(data, &f)
			frames <- f
		}
	}()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	select {
	case <-entered:
	case f := <-frames:
		t.Fatalf("%s sent before the row was written", f.Type)
	}
	select {
	case f := <-frames:
		t.Fatalf("%s sent while the write was blocked", f.Type)
	case <-time.After(500 * time.Millisecond):
	}
	close(release)
	for f := range frames {
		if f.Type == frameResult {
			return
		}
	}
	t.Fatal("no result after the write was released")
}

// [F1224-421] A failed write does not break the conversation, and the next one
// stores everything again.
func TestPresenceSession_CheckpointFailure_NextSuccessRepairs(t *testing.T) {
	logs := captureLog(t)
	st := &hookStore{Store: newStore(t)}
	var writes atomic.Int32
	st.set(nil, func(context.Context) error {
		if writes.Add(1) == 2 {
			return errors.New("disk full")
		}
		return nil
	}, nil)
	env := newEnv(t, Config{Store: st, Starter: recording("answer-text-")})
	conn, id := env.mustConnect()
	for i := 1; i <= 3; i++ {
		wantResult(t, ask(t, conn, fmt.Sprintf("question-text-%d", i)), map[string]any{"status": "completed"})
	}
	rec, ok := row(t, st, id)
	if !ok || len(rec.Turns) != 3 || rec.Turns[1].User != "question-text-2" {
		t.Fatalf("row = %v %+v, want all three turns", ok, rec.Turns)
	}
	out := logs.String()
	if !strings.Contains(out, "level=WARN") || strings.Contains(out, "question-text") || strings.Contains(out, "answer-text") {
		t.Fatalf("log = %q", out)
	}
}

// [F1224-422] After a restart the same id brings back the conversation, its
// frame numbering and its recent runs.
func TestPresenceSession_RecoveryStateSurvivesProcessRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "presence.db")
	st := openStore(t, path)
	before := newEnv(t, Config{Store: st, Starter: recording("a")})
	conn, id := before.mustConnect()
	firstRun := ask(t, conn, "q1").str("run_id")
	before.leave(conn, id)
	stored, ok := row(t, st, id)
	if !ok || stored.LastSeq < 1 {
		t.Fatalf("row = %v %+v", ok, stored)
	}
	before.srv.Close()

	after := recording("b")
	st2 := openStore(t, path)
	env := newEnv(t, Config{Store: st2, Starter: after})
	conn, frames := env.resume(id)
	if len(frames) != 3 || frames[0].state() != "RECONNECTING" || frames[1].Type != frameContext {
		t.Fatalf("frames = %+v, want RECONNECTING, context.updated, READY", frames)
	}
	if frames[0].Seq <= stored.LastSeq {
		t.Fatalf("seq = %d, want more than the stored %d", frames[0].Seq, stored.LastSeq)
	}
	got := summaryOf(t, frames)
	if len(got) != 1 {
		t.Fatalf("summary = %+v", got)
	}
	runs, _ := frames[1].Payload["recent_runs"].([]any)
	if len(runs) != 1 || runs[0].(map[string]any)["run_id"] != firstRun {
		t.Fatalf("recent_runs = %+v, want %s", runs, firstRun)
	}
	secondRun := ask(t, conn, "q2").str("run_id")
	wantHistory(t, after.history(1), userMsg("q1"), botMsg("a1"))
	rec, _ := row(t, st2, id)
	if len(rec.Runs) != 2 || rec.Runs[0].RunID != firstRun || rec.Runs[1].RunID != secondRun {
		t.Fatalf("stored runs = %+v, want %s then %s", rec.Runs, firstRun, secondRun)
	}
	env.leave(conn, id)
	resumesAfterLastSeq(t, env, id)
}

// resumesAfterLastSeq resumes id as a page that has seen frame 1000 and wants
// the numbering to go on from there.
func resumesAfterLastSeq(t *testing.T, env *testEnv, id string) {
	t.Helper()
	code, resp := env.post(fmt.Sprintf(`{"resume_id":%q,"last_seq":1000}`, id))
	if code != http.StatusCreated || !resp.Resumed {
		t.Fatalf("resume = %d %+v", code, resp)
	}
	if _, frames := env.connect(id, ""); frames[0].Seq != 1001 {
		t.Fatalf("seq = %d, want 1001 after last_seq 1000", frames[0].Seq)
	}
}

// [F1224-422] A new conversation gets no recovery frames.
func TestPresenceSession_FreshSessionNoRecoveryFrames(t *testing.T) {
	env := newEnv(t, Config{Store: newStore(t)})
	code, got := env.post("")
	if code != http.StatusCreated || got.Resumed {
		t.Fatalf("post = %d %+v", code, got)
	}
	conn, frames := env.connect(got.ID, "")
	if len(frames) != 1 || frames[0].Seq != 1 {
		t.Fatalf("frames = %+v, want READY alone", frames)
	}
	expectNoFrame(t, conn)
}

// [F1224-423]
func TestPresenceChannel_ResumeValidation(t *testing.T) {
	env := newEnv(t, Config{Store: newStore(t)})
	id := uuid.NewString()
	bad := map[string]string{
		"not json":          `{`,
		"not an object":     `[]`,
		"resume_id text":    `{"resume_id":"abc"}`,
		"resume_id empty":   `{"resume_id":""}`,
		"negative last_seq": `{"resume_id":"` + id + `","last_seq":-1}`,
		"huge last_seq":     `{"last_seq":9007199254740993}`,
		"fraction":          `{"last_seq":1.5}`,
		"2 KB":              `{"pad":"` + strings.Repeat("a", 2048) + `"}`,
	}
	for name, body := range bad {
		if code, got := env.post(body); code != http.StatusBadRequest || got.Error != "invalid_request" {
			t.Errorf("%s = %d %+v, want 400 invalid_request", name, code, got)
		}
	}
	good := map[string]string{
		"empty":           "",
		"empty object":    `{}`,
		"unknown field":   `{"nope":1}`,
		"largest seq":     `{"last_seq":9007199254740992}`,
		"odd client_id":   `{"client_id":7}`,
		"null resume_id":  `{"resume_id":null}`,
		"unknown session": resumeBody(id),
	}
	for name, body := range good {
		if code, got := env.post(body); code != http.StatusCreated || got.Resumed {
			t.Errorf("%s = %d %+v, want 201 new", name, code, got)
		}
	}
}

// [F1224-423] An id the client made up is never used; one still waiting in the
// registry is given back.
func TestPresenceSession_IDServerGeneratedOnly(t *testing.T) {
	for name, st := range map[string]store.Store{"store": newStore(t), "no store": nil} {
		t.Run(name, func(t *testing.T) {
			env := newEnv(t, Config{Store: st})
			asked := uuid.NewString()
			code, got := env.post(resumeBody(asked))
			id, err := uuid.Parse(got.ID)
			if code != http.StatusCreated || got.Resumed || got.ID == asked || err != nil || id.Version() != 4 {
				t.Fatalf("post = %d %+v", code, got)
			}
			if _, ok := env.session(asked); ok {
				t.Fatal("a session was made under the client's id")
			}
			code, again := env.post(resumeBody(got.ID))
			if code != http.StatusCreated || !again.Resumed || again.ID != got.ID {
				t.Fatalf("waiting session = %d %+v", code, again)
			}
		})
	}
}

// [F1224-423] Rows are good for 30 days, in their own workspace only.
func TestPresenceRecovery_ExpiredRowNotRestored(t *testing.T) {
	st := newStore(t)
	env := newEnv(t, Config{Store: st})
	other := uuid.New()
	for name, tc := range map[string]struct {
		id   string
		want bool
	}{
		"29 days":            {seed(t, st, nil, 29*24*time.Hour), true},
		"30 days and 1s":     {seed(t, st, nil, 30*24*time.Hour+time.Second), false},
		"other workspace":    {seed(t, st, &other, time.Hour), false},
		"no row by that id ": {uuid.NewString(), false},
	} {
		code, got := env.post(resumeBody(tc.id))
		if code != http.StatusCreated || got.Resumed != tc.want || (got.ID == tc.id) != tc.want {
			t.Errorf("%s = %d %+v, want resumed %v", name, code, got, tc.want)
		}
	}
}

// [F1224-423] A failed lookup is not "not found".
func TestPresenceRecovery_StoreError_Returns503(t *testing.T) {
	st := &hookStore{Store: newStore(t)}
	st.set(func(context.Context) error { return errors.New("down") }, nil, nil)
	env := newEnv(t, Config{Store: st})
	code, got := env.post(resumeBody(uuid.NewString()))
	if code != http.StatusServiceUnavailable || got.Error != "recovery_unavailable" || got.ID != "" {
		t.Fatalf("post = %d %+v", code, got)
	}
	env.hub.reg.mu.Lock()
	defer env.hub.reg.mu.Unlock()
	if n := len(env.hub.reg.sessions); n != 0 {
		t.Fatalf("sessions = %d, want 0", n)
	}
}

// [F1224-424] The page that holds the socket may take it over; another may not.
func TestPresenceChannel_ResumeSameClientTakesOverStaleSocket(t *testing.T) {
	env := newEnv(t, Config{Store: newStore(t), Starter: recording("a")})
	mine, theirs := uuid.NewString(), uuid.NewString()
	_, got := env.post("")
	conn, _ := env.connect(got.ID, mine)
	ask(t, conn, "q1")
	body := func(client string) string {
		return fmt.Sprintf(`{"resume_id":%q,"client_id":%q}`, got.ID, client)
	}
	for _, b := range []string{body(theirs), body("junk"), resumeBody(got.ID)} {
		if code, r := env.post(b); code != http.StatusConflict || r.Error != "session_already_connected" {
			t.Fatalf("%s = %d %+v, want 409", b, code, r)
		}
	}
	ask(t, conn, "still mine")

	if code, r := env.post(body(mine)); code != http.StatusConflict {
		t.Fatalf("take over = %d %+v, want 409 first", code, r)
	}
	if _, err := readFrameTimeout(t, conn, 2*time.Second); err == nil {
		t.Fatal("the stale socket was not closed")
	}
	waitFor(t, "the retry to resume", func() bool {
		code, r := env.post(body(mine))
		return code == http.StatusCreated && r.Resumed && r.ID == got.ID
	})
}

// [F1224-424] Many resumes of one id end in one session.
func TestPresenceRecovery_ConcurrentResumeSingleSession(t *testing.T) {
	st := &hookStore{Store: newStore(t)}
	id := seed(t, st, nil, time.Hour)
	st.set(delay(20*time.Millisecond), nil, nil)
	env := newEnv(t, Config{Store: st})
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, got := env.post(resumeBody(id))
			if code != http.StatusCreated || got.ID != id || !got.Resumed {
				t.Errorf("resume = %d %+v", code, got)
			}
		}()
	}
	wg.Wait()
	env.hub.reg.mu.Lock()
	defer env.hub.reg.mu.Unlock()
	if n := len(env.hub.reg.sessions); n != 1 {
		t.Fatalf("sessions = %d, want 1", n)
	}
}

// [F1224-424] A resume during teardown waits for the cancelled run to be stored.
func TestPresenceSession_ResumeAfterMidRunReload_SeesCancelledRun(t *testing.T) {
	st := &hookStore{Store: newStore(t)}
	st.set(nil, delay(300*time.Millisecond), nil)
	started := make(chan struct{})
	runID := uuid.New()
	env := newEnv(t, Config{Store: st, Starter: starterFunc(func(
		ctx context.Context, _ uuid.UUID, _ string, _ []runtime.ChatMessage,
	) (runtime.Run, error) {
		close(started)
		<-ctx.Done()
		return runtime.Run{ID: runID, Status: runtime.StatusCancelled}, ctx.Err()
	})})
	conn, id := env.mustConnect()
	sendText(t, conn, "q1")
	<-started
	_ = conn.Close()

	var got created
	waitFor(t, "resume", func() bool {
		var code int
		code, got = env.post(resumeBody(id))
		return code == http.StatusCreated
	})
	if !got.Resumed || got.ID != id {
		t.Fatalf("resume = %+v, want the same session", got)
	}
	_, frames := env.connect(id, "")
	runs, _ := frames[1].Payload["recent_runs"].([]any)
	if len(runs) != 1 || runs[0].(map[string]any)["run_id"] != runID.String() ||
		runs[0].(map[string]any)["status"] != "cancelled" {
		t.Fatalf("recent_runs = %+v, want the cancelled run", runs)
	}
}

const proposedSentence = "I have proposed it."

func proposing() *recorder {
	return &recorder{fn: func(int, []runtime.ChatMessage) (runtime.Run, error) {
		return answerRun(proposedSentence, "claude-haiku-5-5", runtime.FinishReasonApprovalRequired), nil
	}}
}

// [F1224-425] An approval sentence reaches the model once after a resume, and
// is not sent to the page.
func TestPresenceRecovery_ApprovalNoteSurvivesResumeOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "presence.db")
	before := newEnv(t, Config{Store: openStore(t, path), Starter: proposing()})
	conn, id := before.chat("q1")
	before.hub.AppendHistory(uuid.MustParse(id), "done")
	before.leave(conn, id)

	after := recording("a")
	env := newEnv(t, Config{Store: openStore(t, path), Starter: after})
	conn, frames := env.resume(id)
	got := summaryOf(t, frames)
	if len(got) != 1 {
		t.Fatalf("summary = %+v", got)
	}
	g := got[0].(map[string]any)
	if g["assistant"] != "" || g["proposal"] != true {
		t.Fatalf("group = %+v, want no assistant text and proposal true", g)
	}
	for _, f := range frames {
		if strings.Contains(f.raw, "done") || strings.Contains(f.raw, proposedSentence) {
			t.Fatalf("sentence sent to the page: %s", f.raw)
		}
	}
	ask(t, conn, "q2")
	wantHistory(t, after.history(1), userMsg("q1"), botMsg(proposedSentence), botMsg("done"))
}

// [F1224-425] A session that left memory gets the sentence written to its row,
// redacted and clipped like any other.
func TestHub_AppendHistory_OfflineSessionWritesRow(t *testing.T) {
	st := newStore(t)
	rec := recording("a")
	env := newEnv(t, Config{Store: st, Starter: rec})
	conn, id := env.chat("q1")
	sid := uuid.MustParse(id)
	env.leave(conn, id)
	before, _ := row(t, st, id)

	env.hub.AppendHistory(sid, "done")
	after, _ := row(t, st, id)
	if after.LastSeq != before.LastSeq || len(after.Runs) != 1 {
		t.Fatalf("row = %+v, want seq and runs kept", after)
	}
	conn, _ = env.resume(id)
	ask(t, conn, "q2")
	wantHistory(t, rec.history(2), userMsg("q1"), botMsg("a1"), botMsg("done"))
	env.leave(conn, id)

	env.hub.AppendHistory(sid, fakeKey+" "+strings.Repeat("é", 900))
	got, _ := row(t, st, id)
	notes := got.Turns[len(got.Turns)-1].Notes
	noKeyWithin(t, got.Turns, 401)
	if len(notes) == 0 || utf8.RuneCountInString(notes[len(notes)-1]) > 401 {
		t.Fatalf("notes = %d", len(notes))
	}
	for i := 1; i <= 5; i++ {
		env.hub.AppendHistory(sid, fmt.Sprintf("s%d", i))
	}
	got, _ = row(t, st, id)
	if notes = got.Turns[len(got.Turns)-1].Notes; !slices.Equal(notes, []string{"s2", "s3", "s4", "s5"}) {
		t.Fatalf("notes = %q, want the newest 4", notes)
	}
}

// [F1224-425] Sentences added while the session is torn down survive the write
// of the cancelled run.
func TestHub_AppendHistory_DuringTeardown(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	st := newStore(t)
	env := newEnv(t, Config{Store: st, Starter: starterFunc(func(
		context.Context, uuid.UUID, string, []runtime.ChatMessage,
	) (runtime.Run, error) {
		if calls.Add(1) == 1 {
			return completedRun("a1", 0), nil
		}
		close(started)
		<-release
		return runtime.Run{ID: uuid.New(), Status: runtime.StatusCancelled}, nil
	})})
	conn, id := env.chat("q1")
	s, _ := env.session(id)
	sendText(t, conn, "q2")
	<-started
	_ = conn.Close()
	waitFor(t, "teardown to start", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.closed
	})
	env.hub.AppendHistory(uuid.MustParse(id), "first done")
	env.hub.AppendHistory(uuid.MustParse(id), "second done")
	close(release)
	waitFor(t, "teardown", func() bool { _, ok := env.session(id); return !ok })
	got, _ := row(t, st, id)
	want := []string{"first done", "second done"}
	if len(got.Turns) != 2 || !slices.Equal(got.Turns[0].Notes, want) || len(got.Runs) != 2 {
		t.Fatalf("row = %+v runs %+v, want both sentences, q2 and both runs", got.Turns, got.Runs)
	}
	// The line dropped before q2 was answered: it is kept, unfinished. [F1224-789]
	if q2 := got.Turns[1]; q2.User != "q2" || !q2.Unfinished || len(q2.Notes) != 0 {
		t.Fatalf("last = %+v, want the unfinished q2 without a sentence", q2)
	}
}

// [F1224-425] A sentence never creates a row or extends an expired one.
func TestHub_AppendHistory_NeverCreatesOrRevivesRow(t *testing.T) {
	st := newStore(t)
	env := newEnv(t, Config{Store: st})
	deleted := seed(t, st, nil, time.Hour)
	if err := st.Delete(context.Background(), nil, uuid.MustParse(deleted)); err != nil {
		t.Fatalf("delete: %v", err)
	}
	expired := seed(t, st, nil, 31*24*time.Hour)
	before, _ := row(t, st, expired)
	unknown := uuid.NewString()
	live := seed(t, st, nil, time.Hour)
	for _, id := range []string{deleted, expired, unknown, live} {
		env.hub.AppendHistory(uuid.MustParse(id), "late")
	}
	if got, _ := row(t, st, live); len(got.Turns[0].Notes) != 1 {
		t.Fatalf("a live row did not get the sentence: %+v", got.Turns)
	}
	for _, id := range []string{deleted, unknown} {
		if _, ok := row(t, st, id); ok {
			t.Fatalf("a row was created for %s", id)
		}
	}
	after, _ := row(t, st, expired)
	if !after.UpdatedAt.Equal(before.UpdatedAt) || len(after.Turns[0].Notes) != 0 {
		t.Fatalf("expired row changed: %+v", after)
	}
}

// [F1224-425] A sentence that races with a resume is there exactly once.
func TestHub_AppendHistory_RaceWithResume(t *testing.T) {
	st := &hookStore{Store: newStore(t)}
	rec := recording("a")
	env := newEnv(t, Config{Store: st, Starter: rec})
	for i := 1; i <= 50; i++ {
		id := seed(t, st, nil, time.Hour)
		st.set(delay(2*time.Millisecond), nil, nil)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			env.hub.AppendHistory(uuid.MustParse(id), "done")
		}()
		go func() {
			defer wg.Done()
			env.post(resumeBody(id))
		}()
		wg.Wait()
		conn, _ := env.connect(id, "")
		ask(t, conn, "q")
		n := 0
		for _, m := range rec.history(i) {
			if m.Content == "done" {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("round %d: the sentence appears %d times in %+v", i, n, rec.history(i))
		}
		env.leave(conn, id)
	}
}

const newConversation = "user.new_conversation"

// [F1224-426] Only the sender's own row goes, whatever the payload says.
func TestPresenceChannel_NewConversation_DeletesOwnRowOnly(t *testing.T) {
	st := newStore(t)
	env := newEnv(t, Config{Store: st, Starter: recording("a")})
	connA, a := env.chat("qa")
	_, b := env.chat("qb")
	sendFrame(t, connA, newConversation, map[string]string{"id": b})
	waitFor(t, "the row to go", func() bool { _, ok := row(t, st, a); return !ok })
	if _, ok := row(t, st, b); !ok {
		t.Fatal("the other session's row was deleted")
	}
	wantResult(t, ask(t, connA, "after"), map[string]any{"status": "completed"})
	if _, ok := row(t, st, a); ok {
		t.Fatal("the deleted row came back")
	}
}

// [F1224-426] A run that was in flight does not write the row again.
func TestPresenceSession_NewConversation_InFlightDoesNotResurrectRow(t *testing.T) {
	st := newStore(t)
	started, cancelled := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	env := newEnv(t, Config{Store: st, Starter: starterFunc(func(
		ctx context.Context, _ uuid.UUID, _ string, _ []runtime.ChatMessage,
	) (runtime.Run, error) {
		if calls.Add(1) == 1 {
			return completedRun("a1", 0), nil
		}
		close(started)
		<-ctx.Done()
		close(cancelled)
		return runtime.Run{ID: uuid.New(), Status: runtime.StatusCancelled}, ctx.Err()
	})})
	conn, id := env.chat("q1")
	if _, ok := row(t, st, id); !ok {
		t.Fatal("no row to delete")
	}
	sendText(t, conn, "q2")
	<-started
	sendFrame(t, conn, newConversation, nil)
	waitFor(t, "the row to go", func() bool { _, ok := row(t, st, id); return !ok })
	env.leave(conn, id)
	<-cancelled
	if _, ok := row(t, st, id); ok {
		t.Fatal("the cancelled run wrote the row again")
	}
	if code, got := env.post(resumeBody(id)); code != http.StatusCreated || got.Resumed {
		t.Fatalf("resume = %d %+v, want a new conversation", code, got)
	}
}

// [F1224-426] A failed delete is only logged.
func TestPresenceSession_NewConversation_DeleteFailureLogged(t *testing.T) {
	logs := captureLog(t)
	st := &hookStore{Store: newStore(t)}
	env := newEnv(t, Config{Store: st, Starter: recording("answer-text-")})
	conn, _ := env.chat("question-text")
	st.set(nil, nil, func(context.Context) error { return errors.New("locked") })
	sendFrame(t, conn, newConversation, nil)
	sendText(t, conn, "")
	f := readFrame(t, conn)
	wantResult(t, f, map[string]any{"status": statusRejected, "error_code": errCodeInvalidText})
	out := logs.String()
	if strings.Count(out, "level=WARN") != 1 || strings.Contains(out, "question-text") ||
		strings.Contains(out, "answer-text") {
		t.Fatalf("log = %q, want one warning without content", out)
	}
}

// [F1224-426] A sentence being written while the user starts over does not
// leave a row behind.
func TestRecovery_NewConversationVsAppend(t *testing.T) {
	st := &hookStore{Store: newStore(t)}
	env := newEnv(t, Config{Store: st, Starter: recording("a")})
	conn, id := env.chat("q1")
	hook, entered, release := gate()
	st.set(nil, hook, nil)
	appended := make(chan struct{})
	go func() {
		defer close(appended)
		env.hub.AppendHistory(uuid.MustParse(id), "done")
	}()
	select {
	case <-entered:
	case <-appended:
		t.Fatal("the sentence was not written")
	}
	sendFrame(t, conn, newConversation, nil)
	time.Sleep(50 * time.Millisecond)
	close(release)
	<-appended
	waitFor(t, "the row to go", func() bool { _, ok := row(t, st, id); return !ok })
	env.hub.AppendHistory(uuid.MustParse(id), "after")
	env.leave(conn, id)
	if _, ok := row(t, st, id); ok {
		t.Fatal("the row came back")
	}
}

// reanswered asks Q, has it answered again by strong, optionally selects a
// version, then restarts and returns the model history and context frames.
func reanswered(t *testing.T, strong *recorder, selected int) ([]runtime.ChatMessage, []any) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "presence.db")
	before := newEnv(t, Config{Store: openStore(t, path), Starter: recording("a"), Retry: strong})
	conn, id := before.mustConnect()
	turn := ask(t, conn, "Q").str("turn_id")
	retryTurn(t, conn, turn)
	if selected != 0 {
		sendSelect(t, conn, turn, selected)
		sendText(t, conn, "")
		readFrame(t, conn) // the select has been handled
	}
	before.leave(conn, id)

	after := recording("z")
	env := newEnv(t, Config{Store: openStore(t, path), Starter: after})
	conn, frames := env.resume(id)
	ask(t, conn, "Q2")
	return after.history(1), summaryOf(t, frames)
}

// [F1224-427]
func TestRecovery_RetryReplacesGroup(t *testing.T) {
	hist, summary := reanswered(t, recording("s"), 0)
	wantHistory(t, hist, userMsg("Q"), botMsg("s1"))
	if len(summary) != 1 {
		t.Fatalf("summary = %+v, want one group", summary)
	}
}

// [F1224-427]
func TestRecovery_SelectIsPersisted(t *testing.T) {
	hist, _ := reanswered(t, recording("s"), 1)
	wantHistory(t, hist, userMsg("Q"), botMsg("a1"))
}

// [F1224-427] A proposal stays even when the other answer is selected.
func TestRecovery_PinnedProposalSurvives(t *testing.T) {
	hist, summary := reanswered(t, proposing(), 1)
	wantHistory(t, hist, userMsg("Q"), botMsg("a1"), botMsg(proposedSentence))
	g := summary[0].(map[string]any)
	if g["assistant"] != "a1" || g["proposal"] != true {
		t.Fatalf("group = %+v", g)
	}
}

// [F1224-427] A restored turn is never sent to a model again.
func TestRecovery_RestoredTurnNotRetryable(t *testing.T) {
	st := newStore(t)
	strong := recording("s")
	env := newEnv(t, Config{Store: st, Starter: recording("a"), Retry: strong})
	conn, _ := env.resume(seed(t, st, nil, time.Hour))
	s := func() *Session {
		env.hub.reg.mu.Lock()
		defer env.hub.reg.mu.Unlock()
		for _, s := range env.hub.reg.sessions {
			return s
		}
		return nil
	}()
	s.mu.Lock()
	held := s.history[0].turnID.String()
	s.mu.Unlock()
	for _, id := range []string{held, uuid.Nil.String(), uuid.NewString()} {
		refused(t, conn, id, errCodeReanswerUnavailable)
	}
	if strong.calls() != 0 {
		t.Fatalf("strong calls = %d, want 0", strong.calls())
	}
}
