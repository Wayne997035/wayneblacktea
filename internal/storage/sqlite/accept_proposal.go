package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v3/internal/proposal"
	"github.com/Wayne997035/wayneblacktea/v3/internal/validator"
	"github.com/google/uuid"
)

// AcceptDeps groups the concrete SQLite store handles sqliteAcceptAdapter
// needs. Threaded in from a storage.ServerStores by internal/storage's
// AcceptSeam — see proposal.PgAcceptDeps's doc comment for why AcceptSeam
// itself lives in internal/storage rather than internal/proposal or here.
type AcceptDeps struct {
	Proposal  *ProposalStore
	GTD       *GTDStore
	Learning  *LearningStore
	Decision  *DecisionStore
	Knowledge *KnowledgeStore
	// ActorSessionID, when non-empty, is stamped on decisions accepted through
	// this adapter (decisions.actor_session_id audit attribution). Empty (the
	// HTTP factory's value) keeps the column NULL. [F1208-122]
	ActorSessionID string
}

// sqliteAcceptAdapter is the SQLite-backed proposal.AcceptAdapter used by
// internal/storage's AcceptSeam. Constructed fresh per Accept call via
// NewAcceptAdapter; holds the open *sql.Tx as state between the interface's
// method calls (see proposal.AcceptAdapter's doc comment — not safe for
// concurrent reuse across calls).
type sqliteAcceptAdapter struct {
	proposal.BaseAcceptAdapter
	id   uuid.UUID
	deps AcceptDeps
	tx   *sql.Tx
}

// NewAcceptAdapter constructs a fresh sqliteAcceptAdapter for one
// proposal.AcceptOrchestration(ctx, id, adapter) call.
func NewAcceptAdapter(id uuid.UUID, deps AcceptDeps) proposal.AcceptAdapter {
	return &sqliteAcceptAdapter{id: id, deps: deps}
}

func (a *sqliteAcceptAdapter) ReadPending(ctx context.Context) (*db.PendingProposal, error) {
	return a.deps.Proposal.Get(ctx, a.id)
}

// PrepareOutOfBand overrides BaseAcceptAdapter's no-op only for
// TypeKnowledge: it runs KnowledgeStore.Prepare (URL dedup only — SQLite has
// no embedding client wired up yet, see knowledge.PreparedItem.Vec's doc
// comment) before any transaction opens. The other types fall through to
// the embedded BaseAcceptAdapter.
func (a *sqliteAcceptAdapter) PrepareOutOfBand(ctx context.Context, prop *db.PendingProposal) (any, error) {
	if proposal.Type(prop.Type) != proposal.TypeKnowledge {
		prepared, err := a.BaseAcceptAdapter.PrepareOutOfBand(ctx, prop)
		if err != nil {
			return nil, fmt.Errorf("%w", err)
		}
		return prepared, nil
	}
	kp, err := proposal.DecodeKnowledgePayload(prop.Payload)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	if a.deps.Knowledge == nil {
		return nil, fmt.Errorf("knowledge proposal materialisation requires SQLite knowledge store")
	}
	prep, err := a.deps.Knowledge.Prepare(ctx, knowledge.AddItemParams{
		Type:    string(knowledge.TypeTIL),
		Title:   kp.Title,
		Content: kp.Content,
		Tags:    kp.Tags,
		Source:  prop.ProposedBy.String,
	})
	if err != nil {
		// [F1208-124] context is added one level up by AcceptOrchestration;
		// ErrDuplicate stays errors.As-detectable through OpError.Unwrap.
		return nil, &proposal.OpError{Op: "creating knowledge item", Err: err}
	}
	return prep, nil
}

func (a *sqliteAcceptAdapter) BeginTx(ctx context.Context) error {
	tx, err := a.deps.Proposal.DB().conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w", err) // context added one level up by AcceptOrchestration
	}
	a.tx = tx
	return nil
}

// Materialize creates the entity for TypeDecision, TypeGoal, TypeProject and
// TypeConcept inside the open tx. TypeKnowledge is wired via
// materializeKnowledge below [F184-02], consuming the knowledge.PreparedItem
// PrepareOutOfBand computed before BeginTx. TypeTask is wired via
// materializeTask below, which copies the PG adapter's return contract.
// TypePlaybook is not tx-wired: the playbook store has no transactional form.
func (a *sqliteAcceptAdapter) Materialize(ctx context.Context, prop *db.PendingProposal, prepared any) (any, error) {
	switch proposal.Type(prop.Type) {
	case proposal.TypeDecision:
		return a.materializeDecision(ctx, prop)
	case proposal.TypeGoal:
		return a.materializeGoal(ctx, prop)
	case proposal.TypeProject:
		return a.materializeProject(ctx, prop)
	case proposal.TypeConcept:
		return a.materializeConcept(ctx, prop)
	case proposal.TypeConceptStatus:
		return a.materializeConceptStatus(ctx, prop)
	case proposal.TypeKnowledge:
		return a.materializeKnowledge(ctx, prepared)
	case proposal.TypeTask:
		return a.materializeTask(ctx, prop)
	case proposal.TypePlaybook:
		return nil, fmt.Errorf("A1-seam TODO: %s materialize not yet tx-wired on sqlite", prop.Type)
	default:
		return nil, fmt.Errorf("unknown proposal type %q", prop.Type)
	}
}

// materializeDecision inserts the TypeDecision row inside the open tx and
// returns the full *db.Decision, read back through that same tx (see the
// re-read below). Matches pgAcceptAdapter.materializeDecision's return type so
// the HTTP handler can surface confirmResponse.Decision identically on both
// backends (decision cbbbf686: the two backends are functionally identical);
// the read-back must go through a.tx because the single pooled connection is
// held by it (see ResolveAccepted's note below).
func (a *sqliteAcceptAdapter) materializeDecision(ctx context.Context, prop *db.PendingProposal) (any, error) {
	dp, err := proposal.DecodeDecisionParams(prop.Payload)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	if a.deps.Decision == nil {
		return nil, fmt.Errorf("decision proposal materialisation requires SQLite decision store")
	}
	dp.ActorSessionID = a.deps.ActorSessionID // [F1208-122] empty string maps to NULL via nullStringIfEmpty
	decisionID, err := a.deps.Decision.LogTx(ctx, a.tx, dp)
	if err != nil {
		return nil, &proposal.OpError{Op: "creating decision", Err: err} // [F1208-124]
	}
	dec, err := a.deps.Decision.decisionByIDTx(ctx, a.tx, decisionID)
	if err != nil { // [F205-02] the tx read-back that makes SQLite return *db.Decision like PG
		return nil, fmt.Errorf("re-reading decision %s: %w", decisionID, err)
	}
	return dec, nil
}

func (a *sqliteAcceptAdapter) materializeGoal(ctx context.Context, prop *db.PendingProposal) (any, error) {
	gp, err := proposal.DecodeGoalParams(prop.Payload)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	if a.deps.GTD == nil {
		return nil, fmt.Errorf("goal proposal materialisation requires SQLite gtd store")
	}
	goalID, err := a.deps.GTD.CreateGoalTx(ctx, a.tx, gp)
	if err != nil {
		return nil, &proposal.OpError{Op: "creating goal", Err: err} // [F1208-124]
	}
	return map[string]string{"id": goalID.String(), "title": gp.Title}, nil
}

func (a *sqliteAcceptAdapter) materializeProject(ctx context.Context, prop *db.PendingProposal) (any, error) {
	pp, err := proposal.DecodeProjectParams(prop.Payload)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	if a.deps.GTD == nil {
		return nil, fmt.Errorf("project proposal materialisation requires SQLite gtd store")
	}
	projectID, err := a.deps.GTD.CreateProjectTx(ctx, a.tx, pp)
	if err != nil {
		return nil, &proposal.OpError{Op: "creating project", Err: err} // [F1208-124]
	}
	return map[string]string{"id": projectID.String(), "name": pp.Name, "title": pp.Title}, nil
}

// materializeConcept inserts the concepts row and its initial review_schedule
// row inside the open tx and returns the full *db.Concept, read back through
// that same tx. It matches pgAcceptAdapter.materializeConcept's return type so
// the HTTP handler can surface confirmResponse.Concept identically on both
// backends (decision cbbbf686); the read-back must go through a.tx because the
// single pooled connection is held by it (see ResolveAccepted's note below).
func (a *sqliteAcceptAdapter) materializeConcept(ctx context.Context, prop *db.PendingProposal) (any, error) {
	cp, err := proposal.DecodeConceptPayload(prop.Payload)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	if a.deps.Learning == nil {
		return nil, fmt.Errorf("concept proposal materialisation requires SQLite learning store")
	}
	conceptID, err := a.deps.Learning.CreateConceptTx(ctx, a.tx, cp.Title, cp.Content, cp.Tags)
	if err != nil {
		return nil, &proposal.OpError{Op: "creating concept", Err: err} // [F1208-124]
	}
	concept, err := a.deps.Learning.conceptByIDTx(ctx, a.tx, conceptID)
	if err != nil { // [F205-06] the tx read-back that makes SQLite return *db.Concept like PG
		return nil, fmt.Errorf("re-reading concept %s: %w", conceptID, err)
	}
	return concept, nil
}

// materializeConceptStatus changes the status of the concept the proposal
// names inside the open tx and returns that concept; nothing is created.
// [F1224-695]
func (a *sqliteAcceptAdapter) materializeConceptStatus(ctx context.Context, prop *db.PendingProposal) (any, error) {
	id, p, err := proposal.DecodeConceptStatusPayload(prop.Payload)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	if a.deps.Learning == nil {
		return nil, fmt.Errorf("concept_status proposal materialisation requires SQLite learning store")
	}
	concept, err := a.deps.Learning.ApplySuggestedStatusTx(ctx, a.tx, id, p.NewStatus)
	if err != nil {
		return nil, &proposal.OpError{Op: "updating concept status", Err: err}
	}
	return concept, nil
}

// materializeTask inserts the tasks row inside the open tx and returns it, read
// back through that same tx, with the exact return contract of
// pgAcceptAdapter.materializeTask: a *db.Task when the payload raised no
// vagueness warnings, else map[string]any{"task": *db.Task, "warnings":
// []string}. The HTTP handler's response builder relies on both shapes being
// identical on the two backends (decision cbbbf686); the read-back must go
// through a.tx because the single pooled connection is held by it (see
// ResolveAccepted's note below). Decoding runs in the same strict/warn mode
// the PG adapter uses, so a strict-mode vagueness failure is an error here too.
func (a *sqliteAcceptAdapter) materializeTask(ctx context.Context, prop *db.PendingProposal) (any, error) {
	params, warnings, err := proposal.DecodeTaskParams(prop.Payload, validator.StrictModeEnabled())
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	if a.deps.GTD == nil { // [F205-11] nil-store guard: error instead of a nil-receiver panic on CreateTaskTx
		return nil, fmt.Errorf("task proposal materialisation requires SQLite gtd store")
	}
	taskID, err := a.deps.GTD.CreateTaskTx(ctx, a.tx, params)
	if err != nil {
		return nil, &proposal.OpError{Op: "creating task", Err: err} // [F1208-124]
	}
	task, err := a.deps.GTD.taskByIDTx(ctx, a.tx, taskID)
	if err != nil {
		return nil, fmt.Errorf("re-reading task %s: %w", taskID, err)
	}
	if len(warnings) > 0 {
		return map[string]any{"task": task, "warnings": warnings}, nil
	}
	return task, nil
}

// materializeKnowledge inserts the TypeKnowledge row inside the open tx via
// KnowledgeStore.WriteItemTx, consuming the knowledge.PreparedItem
// PrepareOutOfBand computed strictly before BeginTx (ADR 0003 G1
// "先算後寫"). [F184-02] Replaces the former non-tx h.knowledge.AddItem call
// the HTTP handler used to make outside any transaction. prep.Vec is always
// nil on SQLite (no embed client wired — see knowledge.PreparedItem.Vec's
// doc comment); WriteItemTx already honours that.
func (a *sqliteAcceptAdapter) materializeKnowledge(ctx context.Context, prepared any) (any, error) {
	prep, ok := prepared.(knowledge.PreparedItem)
	if !ok {
		return nil, fmt.Errorf("materializeKnowledge: prepared value has unexpected type %T", prepared)
	}
	if a.deps.Knowledge == nil {
		return nil, fmt.Errorf("knowledge proposal materialisation requires SQLite knowledge store")
	}
	item, err := a.deps.Knowledge.WriteItemTx(ctx, a.tx, prep)
	if err != nil {
		return nil, &proposal.OpError{Op: "creating knowledge item", Err: err} // [F1208-124]
	}
	return item, nil
}

func (a *sqliteAcceptAdapter) ResolveAccepted(ctx context.Context) (*db.PendingProposal, error) {
	if err := a.deps.Proposal.ResolveTx(ctx, a.tx, a.id, proposal.StatusAccepted); err != nil {
		return nil, fmt.Errorf("%w", err) // context added one level up by AcceptOrchestration
	}
	// ResolveTx (unlike the Postgres RETURNING-based Resolve) does not return
	// the updated row, and re-reading via a.deps.Proposal.Get here would
	// deadlock: SQLite serialises all access through a single pooled
	// connection (db.SetMaxOpenConns(1) in Open), and that connection is
	// still held open by a.tx — see the identical constraint documented on
	// sqliteBeginTaskAdapter.ResolveGuardBlocked in gtd.go. Read back via the
	// still-open tx instead.
	return a.getPendingTx(ctx)
}

// getPendingTx re-reads the proposal row via the still-open tx, mirroring
// ProposalStore.Get's query but scanning through tx instead of s.db.conn.
func (a *sqliteAcceptAdapter) getPendingTx(ctx context.Context) (*db.PendingProposal, error) {
	const q = `SELECT ` + pendingProposalsSelectCols + ` FROM pending_proposals
		WHERE id = ?1
		  AND (?2 IS NULL OR workspace_id = ?2)
		LIMIT 1`
	p, err := scanPendingProposal(a.tx.QueryRowContext(ctx, q, a.id.String(), a.deps.Proposal.db.workspaceArg()).Scan)
	if err != nil {
		return nil, fmt.Errorf("re-reading resolved proposal %s: %w", a.id, err)
	}
	return &p, nil
}

func (a *sqliteAcceptAdapter) Commit(context.Context) error {
	if err := a.tx.Commit(); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by AcceptOrchestration
	}
	return nil
}

func (a *sqliteAcceptAdapter) Rollback(context.Context) {
	_ = a.tx.Rollback()
}
