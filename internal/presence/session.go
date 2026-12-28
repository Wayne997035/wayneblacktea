// Package presence implements the text slice of the WBT 3.0 Presence Session:
// an in-memory Session, an authenticated same-origin WebSocket control channel,
// a stored summary it can be resumed from and the seam that hands a user message (plus the earlier turns of the same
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

	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v3/internal/perception"
	"github.com/Wayne997035/wayneblacktea/v3/internal/presence/store"
	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
)

// Presence states of the text slice. Only these are entered here.
const (
	StatePreparing    = "PREPARING"
	StateReconnecting = "RECONNECTING"
	StateReady        = "READY"
	StateReasoning    = "REASONING"
	StateDegraded     = "DEGRADED"
)

// Server frame types and result statuses of the wire protocol.
const (
	frameState  = "presence.state"
	frameStep   = "runtime.step"
	frameResult = "runtime.result"
	// frameContext carries the summary of a resumed conversation. [F1224-422]
	frameContext = "context.updated"

	statusRejected = "rejected"

	errCodeBusy        = "busy"
	errCodeInvalidText = "invalid_text"
	errCodeRuntimeErr  = "runtime_error"
	errCodeUnavailable = "runtime_unavailable"
)

// capabilityTimeoutCode is the same word as the timeout error code of
// internal/capability, which does not export it;
// TestPresenceSession_StepAlertMatchesGatewayTimeout pins the two. [F1224-492]
const capabilityTimeoutCode = "timeout"

// writeTimeout bounds every frame write so a stalled client cannot pin the
// session lock forever.
const writeTimeout = 10 * time.Second

// RunStarter is the seam between the control channel and the runtime. history
// is a copy owned by the callee. [F1209-29]
type RunStarter interface {
	Run(ctx context.Context, sessionID uuid.UUID, text string, history []runtime.ChatMessage) (runtime.Run, error)
}

// ImageStarter is a RunStarter that can also run a message with a picture.
// [F1224-533]
type ImageStarter interface {
	RunStarter
	RunWithImage(
		ctx context.Context, sessionID uuid.UUID, text string, history []runtime.ChatMessage, img llm.Image,
	) (runtime.Run, error)
}

// imageRun is one run of an ImageStarter with its picture, seen as a
// RunStarter so the run goroutine is the same with and without one.
type imageRun struct {
	starter ImageStarter
	img     llm.Image
	codes   []perception.Code // of the picture [F1224-583]
}

func (r imageRun) Run(
	ctx context.Context, sessionID uuid.UUID, text string, history []runtime.ChatMessage,
) (runtime.Run, error) {
	run, err := r.starter.RunWithImage(ctx, sessionID, text, history, r.img)
	if err != nil {
		return run, fmt.Errorf("presence: run with image: %w", err)
	}
	return run, nil
}

// withImage returns starter carrying the picture rawID names and that
// picture's id. A non-empty code refuses the request: it is never run without
// the picture. images is nil when no model reads pictures. [F1224-533]
func withImage(starter RunStarter, images *imageStore, rawID string) (RunStarter, uuid.UUID, string) {
	sees, ok := starter.(ImageStarter)
	if images == nil || !ok {
		return nil, uuid.Nil, errCodeImageUnavailable
	}
	id, err := uuid.Parse(rawID)
	if err != nil {
		return nil, uuid.Nil, errCodeImageExpired
	}
	data, codes, code := images.takeRead(id)
	if code != "" {
		return nil, uuid.Nil, code
	}
	img := llm.Image{MediaType: mediaTypeJPEG, Data: data, Note: perception.Note(codes)}
	return imageRun{starter: sees, img: img, codes: codes}, id, ""
}

// pictureCodes are the codes of the picture starter carries, nil without one.
func pictureCodes(starter RunStarter) []perception.Code {
	r, _ := starter.(imageRun)
	return r.codes
}

// addPerceptionLocked puts what was seen in the picture of the run in progress
// into the result of a completed reply. It goes nowhere else: not into the
// history, the summary or a log. Caller holds s.mu. [F1224-583] [F1224-584]
func (s *Session) addPerceptionLocked(result map[string]any, status string, run runtime.Run) {
	if status != string(runtime.StatusCompleted) || s.run == nil || s.run.image == uuid.Nil {
		return
	}
	seen := perception.Empty()
	if run.Perception != nil {
		seen = *run.Perception
	}
	seen.Codes = append([]perception.Code{}, s.run.codes...)
	if len(seen.Codes) == 0 {
		seen.DemoteCodeBasis()
	}
	result[fieldPerception] = seen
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
	run       *runHandle // of the run in progress, nil otherwise
	sent      *sentAnswer
	connected bool
	closed    bool
	conn      *websocket.Conn
	// canRetry says a stronger model is wired, so a finished answer can be
	// offered for re-answering. [F1224-352]
	canRetry bool

	// store is where the summary of this conversation is written, nil when it
	// is not. discarded says the user started over: nothing is written again.
	store     store.Store
	workspace *uuid.UUID
	discarded bool
	// runs are the newest run outcomes; lateNotes are sentences that arrived
	// while the session was being torn down.
	runs      []store.RecentRun
	lateNotes []string
	// pending is the last admitted question while no page has been told how its
	// run ended, nil otherwise. It is already redacted. [F1224-789]
	pending *store.Turn
	// holder is the page that opened the socket; resumed says the page gets
	// the summary when it connects. [F1224-424] [F1224-422]
	holder  uuid.UUID
	resumed bool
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

// attach binds the upgraded connection and moves PREPARING -> READY. A resumed
// session first says it is reconnecting and sends its summary. [F1224-422]
func (s *Session) attach(conn *websocket.Conn, holder uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conn, s.holder = conn, holder
	if s.resumed {
		s.setStateLocked(StateReconnecting)
		s.sendLocked(frameContext, s.contextLocked())
	}
	s.setStateLocked(StateReady)
}

// markClosed flags the session as DEGRADED and unusable. No frame is sent: the
// connection is already gone, and forgetting it keeps a run that ends later
// from writing to it. [F1224-663]
func (s *Session) markClosed() {
	s.mu.Lock()
	s.closed = true
	s.state = StateDegraded
	s.conn = nil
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
	s.conn = nil // the frames after this one are dropped, not tried [F1224-663]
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

// handleText processes one user.text; imageID is "" for a message without a
// picture. Admission (in-flight check, message budget, picture, history copy, REASONING
// transition) happens under s.mu; the run itself executes in a goroutine
// tracked by wg. It reports whether the message was admitted. [F1209-29]
func (s *Session) handleText(
	ctx context.Context, wg *sync.WaitGroup, starter RunStarter, images *imageStore, limit *messageLimit,
	text, imageID string,
) bool {
	trimmed := strings.TrimSpace(text)

	s.mu.Lock()
	defer s.mu.Unlock()
	// A new request, refused or not, ends what a stop could take back. While a
	// run is in flight there is no mark, so a busy refusal changes nothing.
	s.sent = nil
	if trimmed == "" || utf8.RuneCountInString(text) > maxTextRunes {
		s.rejectLocked(errCodeInvalidText)
		return false
	}
	if s.inFlight {
		s.rejectLocked(errCodeBusy)
		return false
	}
	// Before the picture: a refused message must not use up a look at it. [F1224-660]
	if !limit.allow() {
		s.rejectLocked(errCodeRateLimited)
		return false
	}
	var picture uuid.UUID
	if imageID != "" {
		var code string
		if starter, picture, code = withImage(starter, images, imageID); code != "" {
			s.rejectLocked(code)
			return false
		}
	}
	runCtx, h := s.beginRunLocked(ctx)
	h.image = picture
	h.codes = pictureCodes(starter) // [F1224-583]
	hist := flattenHistory(s.history)
	s.pending = unfinishedTurn(text, picture != uuid.Nil) // [F1224-789]
	s.setStateLocked(StateReasoning)

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer h.finished()
		run, err := safeRun(runCtx, starter, s.id, text, hist)
		s.finishRun(text, run, err)
	}()
	return true
}

// handleRetry processes one answer.retry: the question of turn rawID goes to
// the stronger model with the history from before that turn, so it never sees
// the first answer. A turn with a picture is re-answered with that picture or
// not at all. A refused request calls no model. It reports whether the request
// was admitted. [F1224-351] [F1224-352] [F1224-535]
func (s *Session) handleRetry(
	ctx context.Context, wg *sync.WaitGroup, starter RunStarter, images *imageStore, limit *messageLimit,
	rawID string,
) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = nil // as in handleText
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
	if !limit.allow() { // [F1224-660]
		s.rejectRetryLocked(rawID, errCodeRateLimited)
		return false
	}
	var picture uuid.UUID
	if turn := s.history[at]; turn.hasImage {
		var code string
		if starter, picture, code = withImage(starter, images, turn.imageID.String()); code != "" {
			s.rejectRetryLocked(rawID, code)
			return false
		}
	}
	runCtx, h := s.beginRunLocked(ctx)
	h.image = picture
	h.codes = pictureCodes(starter) // [F1224-583]
	question := s.history[at].question
	hist := flattenHistory(s.history[:at])
	s.setStateLocked(StateReasoning)

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer h.finished()
		run, err := safeRun(runCtx, starter, s.id, question, hist)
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
	at := s.turnIndexLocked(id)
	if at < 0 {
		return
	}
	before := s.history[at].selected
	s.selectVersionLocked(id, version)
	if s.history[at].selected != before {
		s.checkpointLocked() // [F1224-427]
	}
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

// finishRun does, inside ONE critical section: append history (completed or failed)
// -> store the summary -> runtime.step per turn -> runtime.result ->
// presence.state READY -> release the in-flight guard. A user.text sent right after the result waits for this
// lock, so it sees neither a false busy nor a missing history, and its
// REASONING can never precede this run's READY. [F1209-29] [F1209-31]
func (s *Session) finishRun(text string, run runtime.Run, err error) {
	status, code := resultStatus(run, err)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stoppedLocked() {
		proposal := keptProposal(status, run)
		if proposal {
			s.appendTurnLocked(text, answerVersion{text: run.FinalOutput, proposal: true}) // [F1224-500]
		}
		s.pending = nil // the user took it back [F1224-789]
		s.dropRunLocked(run, proposal)
		return
	}
	s.logUnanswered(status, code, run, err)

	p := runPayload(status, code, run)
	if status == string(runtime.StatusCompleted) {
		turnID := s.appendTurnLocked(text, answerVersion{text: run.FinalOutput, proposal: proposed(run)})
		p[fieldTurnID], p[fieldVersion] = turnID.String(), 1
		p[fieldCanReanswer] = s.canRetry && !proposed(run)
		s.sent = &sentAnswer{turnID: turnID, version: 1, runID: run.ID, proposal: proposed(run)} // [F1224-499]
	}
	if status == string(runtime.StatusFailed) {
		s.appendFailedLocked(text, code) // [F1224-721]
	}
	// Kept only when no page is left to be told, and never when the model refused
	// it: it would get the later requests refused too. [F1224-789]
	if s.conn != nil || status == string(runtime.StatusCompleted) || code == codeModelRefused {
		s.pending = nil
	}
	s.addPerceptionLocked(p, status, run)
	s.recordRunLocked(status, run)
	s.checkpointLocked() // before the result, so what was seen can be resumed
	s.publishLocked(run, p)
}

// finishRetry is finishRun for answer.retry: only success changes the turn, by
// adding the second version and selecting it; on any other outcome the first
// answer stays and can be asked about again. [F1224-353]
func (s *Session) finishRetry(id uuid.UUID, rawID string, run runtime.Run, err error) {
	status, code := resultStatus(run, err)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stoppedLocked() {
		proposal := keptProposal(status, run)
		if proposal {
			s.pinLocked(id, run.FinalOutput) // no second version [F1224-500]
		}
		s.dropRunLocked(run, proposal)
		return
	}
	s.logUnanswered(status, code, run, err)

	p := runPayload(status, code, run)
	p[fieldTurnID], p[fieldRetry] = rawID, true
	if status == string(runtime.StatusCompleted) &&
		s.addVersionLocked(id, answerVersion{text: run.FinalOutput, proposal: proposed(run)}) {
		p[fieldVersion] = 2
		s.sent = &sentAnswer{turnID: id, version: 2, runID: run.ID, proposal: proposed(run)} // [F1224-499]
	}
	s.addPerceptionLocked(p, status, run)
	s.recordRunLocked(status, run)
	s.checkpointLocked()
	s.publishLocked(run, p)
}

// toolTimedOut reports whether any capability call of turn (from 1) ran out of
// time. [F1224-490]
func toolTimedOut(run runtime.Run, turn int) bool {
	for _, c := range run.Capabilities {
		if c.Turn == turn && c.Outcome.ErrorCode == capabilityTimeoutCode {
			return true
		}
	}
	return false
}

// publishLocked sends the frames that end a run and releases the in-flight
// guard. Caller holds s.mu.
func (s *Session) publishLocked(run runtime.Run, result map[string]any) {
	for i, t := range run.Turns {
		step := map[string]any{
			"turn":          i + 1,
			"finish_reason": string(t.FinishReason),
		}
		if toolTimedOut(run, i+1) {
			step["alert"] = true // the key is absent otherwise [F1224-490]
		}
		s.sendLocked(frameStep, step)
	}

	s.sendLocked(frameResult, result)

	s.setStateLocked(StateReady)
	s.endRunLocked()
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

// SetImages says whether a model that reads pictures is wired. Like
// SetRetryStarter it MUST be called before the server starts serving.
// [F1224-530]
func (h *Hub) SetImages(on bool) {
	if h == nil || h.routes == nil {
		return
	}
	h.routes.cfg.Images = on
}

// AppendHistory adds text as one assistant message to the history of the
// session. It writes no frame. A session that is no longer in memory gets it in
// its stored row; one with no row, a discarded one and a nil Hub are ignored.
// [F1224-312] [F1224-425]
func (h *Hub) AppendHistory(sessionID uuid.UUID, text string) {
	if h == nil {
		return
	}
	h.reg.recoveryMu.Lock()
	defer h.reg.recoveryMu.Unlock()
	if s, ok := h.reg.get(sessionID); ok {
		s.addNote(text)
		return
	}
	h.appendStored(sessionID, text)
}

// registry holds the live sessions of one RegisterRoutes call.
type registry struct {
	// recoveryMu makes "read the row and register the session" and "append a
	// sentence" exclude each other. [F1224-425]
	recoveryMu sync.Mutex

	mu        sync.Mutex
	sessions  map[uuid.UUID]*Session
	max       int
	reapAfter time.Duration
}

func newRegistry(maxSessions int, reapAfter time.Duration) *registry {
	return &registry{sessions: make(map[uuid.UUID]*Session), max: maxSessions, reapAfter: reapAfter}
}

// create adds a new PREPARING session.
func (r *registry) create() (*Session, error) {
	s := newSession()
	if err := r.add(s); err != nil {
		return nil, err
	}
	return s, nil
}

// add puts s in the registry unless its id is already there, and schedules its
// reaper: a session nobody connected to within reapAfter is removed.
// [F1224-424]
func (r *registry) add(s *Session) error {
	r.mu.Lock()
	if _, ok := r.sessions[s.id]; ok {
		r.mu.Unlock()
		return errSessionBusy
	}
	if len(r.sessions) >= r.max {
		r.mu.Unlock()
		return errTooManySessions
	}
	r.sessions[s.id] = s
	r.mu.Unlock()

	time.AfterFunc(r.reapAfter, func() { r.reap(s) })
	return nil
}

// reap is the timer of s. A session nobody holds is removed. One that is held
// but has no connection is in its handshake, which may still fail, so it is
// looked at again. closed is checked first: a closed session has no connection
// either, and its id may belong to a resumed session by now. [F1224-664]
func (r *registry) reap(s *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed:
	case !s.connected:
		s.closed = true
		r.remove(s.id)
	case s.conn == nil:
		time.AfterFunc(r.reapAfter, func() { r.reap(s) })
	}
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
