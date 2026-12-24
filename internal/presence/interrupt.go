package presence

// Stopping a reply: the handle of the run in progress and what user.interrupt
// does with it.

import (
	"context"
	"log/slog"
	"slices"

	"github.com/google/uuid"
)

// runHandle is one run that can be stopped on its own.
type runHandle struct {
	cancel context.CancelFunc
	// done is closed once the run is wound down and s.mu released.
	done chan struct{}
	// interrupted says the user stopped this run. Guarded by Session.mu.
	interrupted bool
}

// sentAnswer marks the answer the last request got, so a stop that crossed it
// on the wire can take it back. It is nil whenever a run is in flight.
// [F1224-499]
type sentAnswer struct {
	turnID  uuid.UUID
	version int // 1 the turn itself, 2 the re-answer
}

// finished is deferred by the goroutine of the run.
func (h *runHandle) finished() {
	h.cancel()
	close(h.done)
}

// beginRunLocked claims the in-flight guard and returns the context of the run,
// derived from the connection's. Caller holds s.mu. [F1224-497]
func (s *Session) beginRunLocked(ctx context.Context) (context.Context, *runHandle) {
	runCtx, cancel := context.WithCancel(ctx)
	h := &runHandle{cancel: cancel, done: make(chan struct{})}
	s.inFlight, s.run = true, h
	return runCtx, h
}

// endRunLocked releases the in-flight guard. Caller holds s.mu.
func (s *Session) endRunLocked() {
	s.inFlight, s.run = false, nil
}

// stoppedLocked reports whether the run being wound down was stopped. Caller
// holds s.mu.
func (s *Session) stoppedLocked() bool {
	return s.run != nil && s.run.interrupted
}

// dropRunLocked winds down a stopped run, whatever it returned: no step, no
// result, nothing for the history. Caller holds s.mu. [F1224-498]
func (s *Session) dropRunLocked() {
	slog.Info("presence: reply stopped", "session", s.id, "outcome", outcomeCancelled, "proposal", false)
	s.setStateLocked(StateReady)
	s.endRunLocked()
}

// interrupt answers one user.interrupt with exactly one runtime.interrupted. It
// runs on the read loop and returns only once a stopped run is wound down, so
// the next message cannot meet a busy session. [F1224-497] [F1224-498]
func (s *Session) interrupt() {
	s.mu.Lock()
	h := s.run
	if h == nil {
		defer s.mu.Unlock()
		s.sendInterruptedLocked(s.retractLocked(), false)
		return
	}
	h.interrupted = true
	h.cancel()
	s.mu.Unlock() // winding the run down takes this lock

	<-h.done
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sendInterruptedLocked(outcomeCancelled, false)
}

// retractLocked takes the marked answer out of the history, once: a turn is
// removed, a re-answer is dropped for the first answer. Without a mark nothing
// is touched, whatever the newest turn is. Caller holds s.mu. [F1224-499]
func (s *Session) retractLocked() (outcome string) {
	m := s.sent
	s.sent = nil
	if m == nil {
		return outcomeNone
	}
	at := s.turnIndexLocked(m.turnID)
	if at < 0 {
		return outcomeNone
	}
	if m.version == 1 {
		s.history = slices.Delete(s.history, at, at+1)
	} else {
		e := &s.history[at]
		e.versions, e.selected = e.versions[:1], 1
	}
	return outcomeRetracted
}

func (s *Session) sendInterruptedLocked(outcome string, proposal bool) {
	s.sendLocked(frameInterrupted, map[string]any{"outcome": outcome, "proposal": proposal})
}
