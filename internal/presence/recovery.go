package presence

// Storing a conversation summary, picking it up again after a reload or a
// restart, and dropping it when the user starts over.
//
// Lock order: registry.recoveryMu first, then either registry.mu or Session.mu.
// Session.mu is never taken while registry.mu is held.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/presence/store"
	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
)

const (
	// sessionRetention is how long after its last write a row can be resumed.
	// [F1224-423]
	sessionRetention = 30 * 24 * time.Hour
	// maxRecentRuns is how many run outcomes a row keeps. [F1224-421]
	maxRecentRuns = 5
	// dbTimeout bounds every store call.
	dbTimeout = 2 * time.Second

	maxResumeBody = 1024
	// maxLastSeq is the largest integer a browser holds exactly.
	maxLastSeq = 1 << 53
)

var errRecoveryUnavailable = errors.New("presence: recovery unavailable")

// dbContext is deliberately not derived from the connection: the write of a run
// that a disconnect cancelled must still happen. [F1224-421]
//
// contextcheck itself reads the nolint marks of the functions below, so
// nolintlint sees nothing left to silence and would call them unused.
func dbContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), dbTimeout)
}

// persistTo gives the session the store its summary is written to; nil st means
// nothing is written.
func (s *Session) persistTo(st store.Store, ws *uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.store, s.workspace = st, ws
}

// checkpointLocked writes the whole summary. A failed write is only logged: the
// next one carries everything again. Caller holds s.mu, so no write can follow
// the delete of a discarded conversation. [F1224-421] [F1224-426]
//
//nolint:contextcheck,nolintlint // the write must outlive the connection's context, see dbContext
func (s *Session) checkpointLocked() {
	if s.discarded || s.store == nil {
		return
	}
	ctx, cancel := dbContext()
	defer cancel()
	err := s.store.Upsert(ctx, s.workspace, store.Record{
		ID: s.id, LastSeq: s.seq, Turns: withUnfinished(summarize(s.history, s.lateNotes), s.pending), Runs: s.runs,
	})
	if err != nil {
		slog.Warn("presence: summary not stored", "session", s.id, "err", err)
	}
}

// recordRunLocked remembers the outcome of a run that has an id. Caller holds
// s.mu. [F1224-421]
func (s *Session) recordRunLocked(status string, run runtime.Run) {
	if run.ID == uuid.Nil {
		return
	}
	s.runs = append(s.runs, store.RecentRun{
		RunID: run.ID.String(), Status: status, FinishedAt: time.Now().UTC(),
	})
	if n := len(s.runs); n > maxRecentRuns {
		s.runs = slices.Clone(s.runs[n-maxRecentRuns:])
	}
}

// unfinishedEntry is the question of context.updated that got no answer.
// [F1224-789]
type unfinishedEntry struct {
	Text  string `json:"text"`
	Image bool   `json:"image"`
}

type summaryEntry struct {
	User      string `json:"user"`
	Assistant string `json:"assistant"`
	Proposal  bool   `json:"proposal"`
	Image     bool   `json:"image,omitempty"` // [F1224-536]
}

// contextLocked is the context.updated payload: the summary without the
// proposal sentence and the notes, which the page never shows, and the last
// question when it got no answer. Caller holds s.mu. [F1224-422] [F1224-789]
func (s *Session) contextLocked() map[string]any {
	summary := []summaryEntry{}
	for _, t := range summarize(s.history, s.lateNotes) {
		summary = append(summary, summaryEntry{
			User: t.User, Assistant: t.Assistant, Proposal: t.Proposal != "", Image: t.Image,
		})
	}
	out := map[string]any{"summary": summary, "recent_runs": append([]store.RecentRun{}, s.runs...)}
	if p := s.pending; p != nil {
		out["unfinished"] = unfinishedEntry{Text: p.User, Image: p.Image}
	}
	return out
}

// addNote records a sentence the server said. A session that is being torn down
// keeps its history as it was and only stores the sentence. [F1224-425]
func (s *Session) addNote(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.discarded:
		return
	case s.closed:
		s.lateNotes = append(s.lateNotes, text)
	default:
		s.appendNoteLocked(text)
	}
	s.checkpointLocked()
}

// discard forgets the conversation for good: its row is deleted and nothing
// writes it again. [F1224-426]
//
//nolint:contextcheck,nolintlint // the delete must outlive the connection's context, see dbContext
func (s *Session) discard() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discarded = true
	if s.store == nil {
		return
	}
	ctx, cancel := dbContext()
	defer cancel()
	if err := s.store.Delete(ctx, s.workspace, s.id); err != nil {
		slog.Warn("presence: summary not deleted", "session", s.id, "err", err)
	}
}

// takeBack reports whether a session still in memory can be handed to a resume.
// The page that holds its socket, known by client, gets that socket closed so
// that its next try succeeds. [F1224-424]
func (s *Session) takeBack(client uuid.UUID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if s.connected {
		if client != uuid.Nil && client == s.holder && s.conn != nil {
			closeQuietly(s.conn)
		}
		return false
	}
	s.resumed = true
	return true
}

// SetRecovery hands the routes the store of the conversation summaries. Like
// SetRetryStarter it MUST be called before the server starts serving.
// [F1224-428]
func (h *Hub) SetRecovery(st store.Store, workspaceID *uuid.UUID) {
	if h == nil || h.routes == nil {
		return
	}
	h.routes.cfg.Store, h.routes.cfg.WorkspaceID = st, workspaceID
}

// appendStored adds text to the row of a session that is not in memory. A row
// that is missing or expired stays that way. The caller holds
// registry.recoveryMu. [F1224-425]
func (h *Hub) appendStored(id uuid.UUID, text string) {
	if h.routes == nil || h.routes.cfg.Store == nil {
		return
	}
	st, ws := h.routes.cfg.Store, h.routes.cfg.WorkspaceID
	rec, ok, err := readRow(st, ws, id)
	if err != nil {
		slog.Warn("presence: summary not read", "session", id, "err", err)
		return
	}
	if !ok {
		return
	}
	rec.Turns = mergeNote(rec.Turns, text)
	rec.UpdatedAt = time.Time{} // the conversation is in use now
	ctx, cancel := dbContext()
	defer cancel()
	if err := st.Upsert(ctx, ws, rec); err != nil {
		slog.Warn("presence: summary not stored", "session", id, "err", err)
	}
}

// readRow returns the row of id unless it has expired. [F1224-423]
func readRow(st store.Store, ws *uuid.UUID, id uuid.UUID) (store.Record, bool, error) {
	ctx, cancel := dbContext()
	defer cancel()
	rec, ok, err := st.Get(ctx, ws, id)
	if err != nil {
		return store.Record{}, false, fmt.Errorf("presence: read summary: %w", err)
	}
	if !ok || time.Since(rec.UpdatedAt) > sessionRetention {
		return store.Record{}, false, nil
	}
	return rec, true, nil
}

// resumeRequest is the body of POST /presence/sessions. A nil id asks for a new
// conversation.
type resumeRequest struct {
	resumeID uuid.UUID
	lastSeq  int64
	clientID uuid.UUID
}

// readResumeRequest reads and validates the body; an empty one is valid.
// [F1224-423]
func readResumeRequest(w http.ResponseWriter, r *http.Request) (resumeRequest, bool) {
	var out resumeRequest
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxResumeBody))
	if err != nil {
		return out, false
	}
	if len(data) == 0 {
		return out, true
	}
	var body struct {
		ResumeID *string         `json:"resume_id"`
		LastSeq  int64           `json:"last_seq"`
		ClientID json.RawMessage `json:"client_id"`
	}
	if json.Unmarshal(data, &body) != nil || body.LastSeq < 0 || body.LastSeq > maxLastSeq {
		return out, false
	}
	if body.ResumeID != nil {
		if out.resumeID, err = uuid.Parse(*body.ResumeID); err != nil {
			return out, false
		}
	}
	out.lastSeq = body.LastSeq
	// A client_id that is no UUID only means no take-over.
	var client string
	if json.Unmarshal(body.ClientID, &client) == nil {
		out.clientID = parseClientID(client)
	}
	return out, true
}

// parseClientID is the page's id, uuid.Nil when it sent none that is usable.
func parseClientID(s string) uuid.UUID {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil
	}
	return id
}

func (h *handler) create(c echo.Context) error {
	req, ok := readResumeRequest(c.Response(), c.Request())
	if !ok {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid_request"})
	}
	id, resumed, err := h.open(req)
	switch {
	case errors.Is(err, errSessionBusy):
		return c.JSON(http.StatusConflict, map[string]string{"error": "session_already_connected"})
	case errors.Is(err, errTooManySessions):
		return c.JSON(http.StatusTooManyRequests, map[string]string{"error": "too_many_sessions"})
	case err != nil:
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "recovery_unavailable"})
	}
	return c.JSON(http.StatusCreated, map[string]any{"id": id.String(), "resumed": resumed})
}

// open resumes the requested session when it can and starts a new one when
// there is nothing to resume. The response is written by the caller, outside
// every lock.
func (h *handler) open(req resumeRequest) (uuid.UUID, bool, error) {
	if req.resumeID != uuid.Nil {
		resumed, err := h.resume(req)
		if err != nil || resumed {
			return req.resumeID, resumed, err
		}
	}
	s, err := h.reg.create()
	if err != nil {
		return uuid.Nil, false, err
	}
	s.persistTo(h.cfg.Store, h.cfg.WorkspaceID)
	return s.id, false, nil
}

// resume finds the session of req in memory, or rebuilds it from its row. It
// reports false when there is neither. Looking it up and putting it in the
// registry happen under recoveryMu, so one id has one Session and no appended
// sentence falls between the two. [F1224-422] [F1224-424] [F1224-425]
func (h *handler) resume(req resumeRequest) (bool, error) {
	h.reg.recoveryMu.Lock()
	defer h.reg.recoveryMu.Unlock()
	if s, ok := h.reg.get(req.resumeID); ok {
		if !s.takeBack(req.clientID) {
			return false, errSessionBusy
		}
		return true, nil
	}
	if h.cfg.Store == nil {
		return false, nil
	}
	rec, ok, err := readRow(h.cfg.Store, h.cfg.WorkspaceID, req.resumeID)
	if err != nil {
		slog.Warn("presence: resume lookup failed", "err", err)
		return false, errRecoveryUnavailable
	}
	if !ok {
		return false, nil
	}
	s := newSession()
	s.id = rec.ID
	s.history = restoreHistory(rec.Turns)
	_, s.pending = splitUnfinished(rec.Turns) // a second reload keeps it [F1224-789]
	s.runs = slices.Clone(rec.Runs)
	s.seq = max(rec.LastSeq, req.lastSeq)
	s.resumed = true
	s.persistTo(h.cfg.Store, h.cfg.WorkspaceID)
	if err := h.reg.add(s); err != nil {
		return false, err
	}
	return true, nil
}
