package presence

// Stopping a reply: the handle of the run in progress and what user.interrupt
// does with it.

import (
	"context"
	"log/slog"
	"slices"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/perception"
	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
)

// runHandle is one run that can be stopped on its own.
type runHandle struct {
	cancel context.CancelFunc
	// done is closed once the run is wound down and s.mu released.
	done chan struct{}
	// interrupted says the user stopped this run. Guarded by Session.mu.
	interrupted bool
	// proposal says the stopped run had already left a write waiting for the
	// user. Guarded by Session.mu.
	proposal bool
	// image is the picture this run was given, uuid.Nil for none.
	image uuid.UUID
	// codes were read from that picture; kept here because the store may drop
	// it while the run goes on. [F1224-583]
	codes []perception.Code
}

// sentAnswer marks the answer the last request got, so a stop that crossed it
// on the wire can take it back. It is nil whenever a run is in flight.
// [F1224-499]
type sentAnswer struct {
	turnID  uuid.UUID
	version int // 1 the turn itself, 2 the re-answer
	runID   uuid.UUID
	// proposal: the write it reported waiting stays, so it is remembered.
	proposal bool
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

// keptProposal reports whether a stopped run got as far as proposing a write.
// The approval card is already stored, so the model has to know about it.
// [F1224-500]
func keptProposal(status string, run runtime.Run) bool {
	return status == string(runtime.StatusCompleted) && proposed(run)
}

// pinLocked keeps the proposal sentence of a re-answer that is not kept: it
// follows the answer in what the model reads, and neither this turn nor an
// earlier one can be re-answered. Caller holds s.mu. [F1224-500]
func (s *Session) pinLocked(id uuid.UUID, sentence string) {
	if at := s.turnIndexLocked(id); at >= 0 {
		s.history[at].pinned = sentence
	}
}

// dropRunLocked winds down a stopped run, whatever it returned: no step and no
// result. The caller has already put a proposal in the history; nothing else of
// the run goes there. The summary is stored before the stop is answered. Caller
// holds s.mu. [F1224-498] [F1224-501]
func (s *Session) dropRunLocked(run runtime.Run, proposal bool) {
	s.run.proposal = proposal
	s.recordRunLocked(string(runtime.StatusCancelled), run)
	s.checkpointLocked()
	slog.Info("presence: reply stopped", "session", s.id, "outcome", outcomeCancelled, "proposal", proposal)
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
		s.sendInterruptedLocked(s.retractLocked())
		return
	}
	h.interrupted = true
	h.cancel()
	s.mu.Unlock() // winding the run down takes this lock

	<-h.done
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sendInterruptedLocked(outcomeCancelled, h.proposal)
}

// retractLocked takes the marked answer out of the history, once: a turn is
// removed, a re-answer is dropped for the first answer. Without a mark nothing
// is touched, whatever the newest turn is.
//
// A proposal is not taken back, since its card stays: a turn is left as it is,
// and a re-answer leaves its sentence behind. Caller holds s.mu. [F1224-499]
// [F1224-500]
func (s *Session) retractLocked() (outcome string, proposal bool) {
	m := s.sent
	s.sent = nil
	if m == nil {
		return outcomeNone, false
	}
	at := s.turnIndexLocked(m.turnID)
	if at < 0 {
		return outcomeNone, false
	}
	switch {
	case m.version == 2:
		e := &s.history[at]
		if m.proposal {
			s.pinLocked(m.turnID, e.versions[1].text)
		}
		e.versions, e.selected = e.versions[:1], 1
	case !m.proposal:
		s.history = slices.Delete(s.history, at, at+1)
	}
	s.cancelRecentLocked(m.runID)
	s.checkpointLocked() // before the answer, so a reload cannot bring it back
	if m.proposal {
		return outcomeNone, true
	}
	return outcomeRetracted, false
}

// cancelRecentLocked records the run id as cancelled in the recent runs. A run
// that is no longer listed changes nothing. Caller holds s.mu. [F1224-501]
func (s *Session) cancelRecentLocked(id uuid.UUID) {
	want := id.String()
	for i := range s.runs {
		if s.runs[i].RunID == want {
			s.runs[i].Status = string(runtime.StatusCancelled)
		}
	}
}

func (s *Session) sendInterruptedLocked(outcome string, proposal bool) {
	s.sendLocked(frameInterrupted, map[string]any{"outcome": outcome, "proposal": proposal})
}
