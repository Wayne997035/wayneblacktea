// Package presence implements the text slice of the WBT 3.0 Presence Session:
// an in-memory Session, an authenticated same-origin WebSocket control channel
// and the seam that hands a user message (plus the earlier turns of the same
// conversation) to the runtime. [F1209-29]
package presence

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
)

// Presence states of the text slice. Only these four are entered here.
const (
	StatePreparing = "PREPARING"
	StateReady     = "READY"
	StateReasoning = "REASONING"
	StateDegraded  = "DEGRADED"
)

// Server frame types and result statuses of the wire protocol.
const (
	frameState  = "presence.state"
	frameStep   = "runtime.step"
	frameResult = "runtime.result"

	statusRejected = "rejected"

	errCodeBusy        = "busy"
	errCodeInvalidText = "invalid_text"
	errCodeRuntimeErr  = "runtime_error"
	errCodeUnavailable = "runtime_unavailable"
)

// writeTimeout bounds every frame write so a stalled client cannot pin the
// session lock forever.
const writeTimeout = 10 * time.Second

// RunStarter is the seam between the control channel and the runtime. history
// is a copy owned by the callee. [F1209-29]
type RunStarter interface {
	Run(ctx context.Context, sessionID uuid.UUID, text string, history []runtime.ChatMessage) (runtime.Run, error)
}

// frame is the server -> client envelope. seq is strictly increasing from 1
// across every frame of a session. [F1209-29]
type frame struct {
	Type    string `json:"type"`
	Seq     int64  `json:"seq"`
	Payload any    `json:"payload"`
}

var (
	errSessionNotFound = errors.New("presence: session not found")
	errSessionBusy     = errors.New("presence: session already connected")
	errTooManySessions = errors.New("presence: too many sessions")
)

// Session is one in-memory presence session. All fields are guarded by mu;
// mu is held while frames are written so that seq order equals wire order.
type Session struct {
	id uuid.UUID

	mu        sync.Mutex
	state     string
	seq       int64
	history   []historyEntry // [F1224-350]
	inFlight  bool
	connected bool
	closed    bool
	conn      *websocket.Conn
	// canRetry says a stronger model is wired, so a finished answer can be
	// offered for re-answering. [F1224-352]
	canRetry bool
}

func newSession() *Session {
	return &Session{id: uuid.New(), state: StatePreparing}
}

// reserve claims the single connection slot before the upgrade.
func (s *Session) reserve() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errSessionNotFound
	}
	if s.connected {
		return errSessionBusy
	}
	s.connected = true
	return nil
}

// release gives the slot back when the upgrade itself failed.
func (s *Session) release() {
	s.mu.Lock()
	s.connected = false
	s.mu.Unlock()
}

// setRetryable records whether a stronger model is wired.
func (s *Session) setRetryable(yes bool) {
	s.mu.Lock()
	s.canRetry = yes
	s.mu.Unlock()
}

// attach binds the upgraded connection and moves PREPARING -> READY.
func (s *Session) attach(conn *websocket.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conn = conn
	s.setStateLocked(StateReady)
}

// markClosed flags the session as DEGRADED and unusable. No frame is sent: the
// connection is already gone.
func (s *Session) markClosed() {
	s.mu.Lock()
	s.closed = true
	s.state = StateDegraded
	s.mu.Unlock()
}

// sendLocked writes one frame. Caller holds s.mu. A failed write closes the
// connection so the read loop ends and the run context is cancelled.
func (s *Session) sendLocked(typ string, payload any) {
	if s.conn == nil {
		return
	}
	s.seq++
	if err := s.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		s.failWriteLocked(err)
		return
	}
	if err := s.conn.WriteJSON(frame{Type: typ, Seq: s.seq, Payload: payload}); err != nil {
		s.failWriteLocked(err)
	}
}

func (s *Session) failWriteLocked(err error) {
	slog.Warn("presence: write failed", "session", s.id, "err", err)
	if cerr := s.conn.Close(); cerr != nil {
		slog.Debug("presence: close after write failure", "session", s.id, "err", cerr)
	}
}

func (s *Session) setStateLocked(st string) {
	s.state = st
	s.sendLocked(frameState, map[string]any{"state": st})
}

// resultPayload is the runtime.result of a run that produced nothing; callers
// fill in what they have.
func resultPayload(status, code string) map[string]any {
	return map[string]any{
		"status":         status,
		"text":           "",
		"finish_reason":  "",
		"error_code":     code,
		"run_id":         "",
		fieldTurnID:      "",
		fieldVersion:     0,
		fieldModel:       "",
		fieldCanReanswer: false,
		fieldRetry:       false,
	}
}

// rejectLocked sends the single runtime.result of a refused user.text.
func (s *Session) rejectLocked(code string) {
	s.sendLocked(frameResult, resultPayload(statusRejected, code))
}

// rejectRetryLocked sends the single runtime.result of a refused answer.retry.
func (s *Session) rejectRetryLocked(turnID, code string) {
	p := resultPayload(statusRejected, code)
	p[fieldTurnID], p[fieldRetry] = turnID, true
	s.sendLocked(frameResult, p)
}

// handleText processes one user.text. Admission (in-flight check, history
// copy, REASONING transition) happens under s.mu; the run itself executes in a
// goroutine tracked by wg. It reports whether the message was admitted.
// [F1209-29]
func (s *Session) handleText(ctx context.Context, wg *sync.WaitGroup, starter RunStarter, text string) bool {
	trimmed := strings.TrimSpace(text)

	s.mu.Lock()
	defer s.mu.Unlock()
	if trimmed == "" || utf8.RuneCountInString(text) > maxTextRunes {
		s.rejectLocked(errCodeInvalidText)
		return false
	}
	if s.inFlight {
		s.rejectLocked(errCodeBusy)
		return false
	}
	s.inFlight = true
	hist := flattenHistory(s.history)
	s.setStateLocked(StateReasoning)

	wg.Add(1)
	go func() {
		defer wg.Done()
		run, err := safeRun(ctx, starter, s.id, text, hist)
		s.finishRun(text, run, err)
	}()
	return true
}

// handleRetry processes one answer.retry: the question of turn rawID goes to
// the stronger model with the history from before that turn, so it never sees
// the first answer. A refused request calls no model. It reports whether the
// request was admitted. [F1224-351] [F1224-352]
func (s *Session) handleRetry(ctx context.Context, wg *sync.WaitGroup, starter RunStarter, rawID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlight {
		s.rejectRetryLocked(rawID, errCodeBusy)
		return false
	}
	id, err := uuid.Parse(rawID)
	if err != nil {
		id = uuid.Nil // matches no turn
	}
	at, ok := s.retryIndexLocked(id)
	if starter == nil || !ok {
		s.rejectRetryLocked(rawID, errCodeReanswerUnavailable)
		return false
	}
	s.inFlight = true
	question := s.history[at].question
	hist := flattenHistory(s.history[:at])
	s.setStateLocked(StateReasoning)

	wg.Add(1)
	go func() {
		defer wg.Done()
		run, err := safeRun(ctx, starter, s.id, question, hist)
		s.finishRetry(id, rawID, run, err)
	}()
	return true
}

// handleSelect processes one answer.select. There is no response frame; an
// unknown turn or version is ignored. [F1224-350]
func (s *Session) handleSelect(rawID string, version int) {
	id, err := uuid.Parse(rawID)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.selectVersionLocked(id, version)
}

// safeRun calls the starter and converts a nil starter or a panic into an
// error so the session always reaches finishRun.
func safeRun(ctx context.Context, starter RunStarter, id uuid.UUID, text string, hist []runtime.ChatMessage) (run runtime.Run, err error) {
	if starter == nil {
		return runtime.Run{Status: runtime.StatusFailed, ErrorCode: errCodeUnavailable}, nil
	}
	defer func() {
		if r := recover(); r != nil {
			slog.Error("presence: starter panicked", "session", id, "panic", fmt.Sprint(r))
			run, err = runtime.Run{}, errors.New("starter panic")
		}
	}()
	run, err = starter.Run(ctx, id, text, hist)
	if err != nil {
		// finishRun logs it (bounded); the client sees error_code, never err text.
		return run, fmt.Errorf("presence: starter run: %w", err)
	}
	return run, nil
}

// maxLoggedErr bounds the error text in the failure log.
const maxLoggedErr = 512

// boundedErr is the error text for the failure log. A provider error
// (*llm.Retryable) carries a slice of the provider's response body, which can
// echo the user's prompt (OpenRouter's moderation 403 returns flagged_input),
// so only its provider and reason are logged. Any other error is capped at
// maxLoggedErr bytes. [SE229-05] [SE229-R2-02]
func boundedErr(err error) string {
	if err == nil {
		return ""
	}
	var provErr *llm.Retryable
	if errors.As(err, &provErr) {
		return "provider " + provErr.Provider + ": " + provErr.Reason
	}
	msg := err.Error()
	if len(msg) > maxLoggedErr {
		msg = strings.ToValidUTF8(msg[:maxLoggedErr], "") + "…"
	}
	return msg
}

// logUnanswered records a run that ended without an answer. Ops visibility only;
// never the user's text or the history. [SE229-05]
func (s *Session) logUnanswered(status, code string, run runtime.Run, err error) {
	if status == string(runtime.StatusCompleted) {
		return
	}
	slog.Warn("presence: run ended without an answer",
		"session", s.id, "status", status, "error_code", code,
		"finish_reason", string(run.FinishReason), "err", boundedErr(err))
}

// runPayload is the runtime.result of a run that ended. [F1224-351]
func runPayload(status, code string, run runtime.Run) map[string]any {
	p := resultPayload(status, code)
	p["finish_reason"] = string(run.FinishReason)
	if run.ID != uuid.Nil {
		p["run_id"] = run.ID.String()
	}
	if status == string(runtime.StatusCompleted) {
		p["text"] = run.FinalOutput
		if n := len(run.Turns); n > 0 {
			p[fieldModel] = run.Turns[n-1].ModelID
		}
	}
	return p
}

// proposed reports whether run ended with a write waiting for the user.
func proposed(run runtime.Run) bool {
	return run.FinishReason == runtime.FinishReasonApprovalRequired
}

// finishRun does, inside ONE critical section: append history (completed only)
// -> runtime.step per turn -> runtime.result -> presence.state READY -> release
// the in-flight guard. A user.text sent right after the result waits for this
// lock, so it sees neither a false busy nor a missing history, and its
// REASONING can never precede this run's READY. [F1209-29] [F1209-31]
func (s *Session) finishRun(text string, run runtime.Run, err error) {
	status, code := resultStatus(run, err)
	s.logUnanswered(status, code, run, err)

	s.mu.Lock()
	defer s.mu.Unlock()

	p := runPayload(status, code, run)
	if status == string(runtime.StatusCompleted) {
		turnID := s.appendTurnLocked(text, answerVersion{text: run.FinalOutput, proposal: proposed(run)})
		p[fieldTurnID], p[fieldVersion] = turnID.String(), 1
		p[fieldCanReanswer] = s.canRetry && !proposed(run)
	}
	s.publishLocked(run, p)
}

// finishRetry is finishRun for answer.retry: only success changes the turn, by
// adding the second version and selecting it; on any other outcome the first
// answer stays and can be asked about again. [F1224-353]
func (s *Session) finishRetry(id uuid.UUID, rawID string, run runtime.Run, err error) {
	status, code := resultStatus(run, err)
	s.logUnanswered(status, code, run, err)

	s.mu.Lock()
	defer s.mu.Unlock()

	p := runPayload(status, code, run)
	p[fieldTurnID], p[fieldRetry] = rawID, true
	if status == string(runtime.StatusCompleted) &&
		s.addVersionLocked(id, answerVersion{text: run.FinalOutput, proposal: proposed(run)}) {
		p[fieldVersion] = 2
	}
	s.publishLocked(run, p)
}

// publishLocked sends the frames that end a run and releases the in-flight
// guard. Caller holds s.mu.
func (s *Session) publishLocked(run runtime.Run, result map[string]any) {
	for i, t := range run.Turns {
		s.sendLocked(frameStep, map[string]any{
			"turn":          i + 1,
			"finish_reason": string(t.FinishReason),
		})
	}

	s.sendLocked(frameResult, result)

	s.setStateLocked(StateReady)
	s.inFlight = false
}

// resultStatus maps a run outcome to the wire status and error_code. err and
// any provider text never reach the client; only a sanitised Run.ErrorCode.
func resultStatus(run runtime.Run, err error) (status, code string) {
	switch {
	case err != nil:
		status = string(runtime.StatusFailed)
		if run.Status == runtime.StatusCancelled {
			status = string(runtime.StatusCancelled)
		}
	case run.Status == runtime.StatusCompleted, run.Status == runtime.StatusCancelled:
		status = string(run.Status)
	default:
		status = string(runtime.StatusFailed)
	}
	if status == string(runtime.StatusCompleted) {
		return status, ""
	}
	code = sanitizeCode(run.ErrorCode)
	if code == "" && status == string(runtime.StatusFailed) {
		code = errCodeRuntimeErr
	}
	return status, code
}

// sanitizeCode keeps only short snake_case identifiers; anything else (free
// text, secrets) becomes empty.
func sanitizeCode(c string) string {
	if c == "" || len(c) > 64 {
		return ""
	}
	for _, r := range c {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return ""
		}
	}
	return c
}

// Hub lets the server add to the conversation of a live session.
type Hub struct {
	reg    *registry
	routes *handler // the routes of RegisterRoutes; nil in a bare test Hub
}

// SetRetryStarter hands the routes the starter of answer.retry. It MUST be
// called before the server starts serving: it writes the routes' configuration
// without a lock, so a call made while requests are running is a data race.
// [F1224-357]
func (h *Hub) SetRetryStarter(starter RunStarter) {
	if h == nil || h.routes == nil {
		return
	}
	h.routes.cfg.Retry = starter
}

// AppendHistory adds text as one assistant message to the history of the
// session. It writes no frame. A session that is gone or closed, and a nil Hub,
// are ignored. [F1224-312]
func (h *Hub) AppendHistory(sessionID uuid.UUID, text string) {
	if h == nil {
		return
	}
	s, ok := h.reg.get(sessionID)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.appendNoteLocked(text)
}

// registry holds the live sessions of one RegisterRoutes call.
type registry struct {
	mu        sync.Mutex
	sessions  map[uuid.UUID]*Session
	max       int
	reapAfter time.Duration
}

func newRegistry(maxSessions int, reapAfter time.Duration) *registry {
	return &registry{sessions: make(map[uuid.UUID]*Session), max: maxSessions, reapAfter: reapAfter}
}

// create adds a PREPARING session and schedules its reaper: a session nobody
// connected to within reapAfter is removed.
func (r *registry) create() (*Session, error) {
	r.mu.Lock()
	if len(r.sessions) >= r.max {
		r.mu.Unlock()
		return nil, errTooManySessions
	}
	s := newSession()
	r.sessions[s.id] = s
	r.mu.Unlock()

	time.AfterFunc(r.reapAfter, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.connected && !s.closed {
			s.closed = true
			r.remove(s.id)
		}
	})
	return s, nil
}

func (r *registry) get(id uuid.UUID) (*Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	return s, ok
}

func (r *registry) remove(id uuid.UUID) {
	r.mu.Lock()
	delete(r.sessions, id)
	r.mu.Unlock()
}
