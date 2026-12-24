// Package storage's ServerStores bundle is the backend-agnostic surface used
// by every binary that needs domain stores without compile-time coupling to a
// specific backend (Postgres pgxpool vs. SQLite database/sql): cmd/server
// (HTTP plus the in-process MCP), internal/mcprunner (the `wbt mcp` stdio
// server) and cmd/qa-seed [GTD 2fdba553].
//
// Adding a new domain store: extend the interface here, then satisfy it in
// both internal/storage/factory.go bundles (postgresServerStores and
// sqliteServerStores). The compile-time `var _ ServerStores = ...` assertions
// at the bottom of factory.go will keep both backends honest.
package storage

import (
	"io"

	"github.com/Wayne997035/wayneblacktea/v2/internal/arch"
	"github.com/Wayne997035/wayneblacktea/v2/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v2/internal/behaviorrule"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decay"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/discipline"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/learning"
	"github.com/Wayne997035/wayneblacktea/v2/internal/outcome"
	"github.com/Wayne997035/wayneblacktea/v2/internal/playbook"
	presencestore "github.com/Wayne997035/wayneblacktea/v2/internal/presence/store"
	"github.com/Wayne997035/wayneblacktea/v2/internal/procedural"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/Wayne997035/wayneblacktea/v2/internal/reflection"
	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/session"
	"github.com/Wayne997035/wayneblacktea/v2/internal/skill"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
	"github.com/Wayne997035/wayneblacktea/v2/internal/vision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/watchdog"
	"github.com/Wayne997035/wayneblacktea/v2/internal/websession"
	"github.com/Wayne997035/wayneblacktea/v2/internal/worksession"
	"github.com/Wayne997035/wayneblacktea/v2/internal/workspace"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ServerStores is the backend-agnostic store bundle those entry points consume
// (listed in this file's package doc). It exposes the domain Store interfaces
// plus a Close hook for the underlying connection (pgx pool or SQLite *sql.DB).
//
// PgxPool returns the live *pgxpool.Pool when the bundle is Postgres-backed,
// or nil when the bundle is SQLite-backed. Callers that absolutely require a
// pgx transaction (the proposal accept and plan materialisation flows) MUST
// guard with `if pool := stores.PgxPool(); pool != nil { ... }` and provide the
// SQLite equivalent.
//
// Concrete pg Store accessors (PgGTD / PgProposal / PgLearning / PgKnowledge
// / PgPlaybook) return the concrete *Store on the Postgres bundle so that the
// few code paths that need pgx-typed transactions (proposal materialisation
// across gtd / learning / proposal / knowledge / playbook) can call
// WithTx(tx) or the tx-scoped WriteItemTx/CreateTx-style methods; they return
// nil on the SQLite bundle. New backend-agnostic transactional code SHOULD
// NOT add more such accessors — the longer-term direction is a TxCoordinator
// inside the storage package, not pgx leaking into MCP. PgKnowledge /
// PgPlaybook / SqliteKnowledge / SqlitePlaybook (added for internal/proposal's
// accept-seam adapters) are a bounded exception under ADR 0003
// (docs/adr/0003-dual-backend-orchestration-seam-principle.md), not a
// reversal of this guidance.
type ServerStores interface {
	io.Closer

	GTD() gtd.StoreIface
	Workspace() workspace.StoreIface
	Decision() decision.StoreIface
	Session() session.StoreIface
	Knowledge() knowledge.StoreIface
	Learning() learning.StoreIface
	Proposal() proposal.StoreIface
	Arch() arch.StoreIface
	WorkSession() worksession.StoreIface
	Vision() vision.StoreIface
	Playbook() playbook.StoreIface
	Procedural() procedural.StoreIface
	Atom() atom.StoreIface
	Outcome() outcome.StoreIface
	Skill() skill.StoreIface
	Discipline() discipline.Store
	Reflection() reflection.StoreIface
	BehaviorRule() behaviorrule.StoreIface
	DisciplineEventStore() watchdog.DisciplineEventStoreIface
	// WebSession holds the browser login sessions.
	WebSession() websession.Store
	// PresenceSession holds the presence conversation summaries. [F1224-395]
	PresenceSession() presencestore.Store

	// Persona holds the stored conversation persona. [F1224-373]
	Persona() runtime.PersonaStore

	// AttentionMute holds the notices the user dismissed. [F1224-451]
	AttentionMute() today.MuteStore

	// KnowledgePruner / LearningPruner return decay.PrunerStore for the
	// active backend's knowledge / concepts stores. Both the Postgres and
	// SQLite backends implement decay.PrunerStore via SoftPruneDecayed; the
	// type assertion lives here (backend-internal detail) so callers such as
	// cmd/server's buildPruner never need to type-assert a backend-specific
	// type themselves. Returns nil when the concrete store does not
	// implement the interface (unexpected backend) — the daily prune job for
	// that table is then skipped gracefully, matching prior behavior.
	KnowledgePruner() decay.PrunerStore
	LearningPruner() decay.PrunerStore

	// WorkspaceID returns the workspace UUID configured at startup, or nil
	// when operating in legacy single-workspace mode. Used by MCP tools that
	// need to scope writes (e.g. snapshot) without a raw pgxpool reference.
	WorkspaceID() *uuid.UUID

	// PgxPool returns the underlying pgx pool when this bundle is the
	// Postgres backend, or nil for any other backend. Used only by code
	// paths that legitimately need a pgx-typed transaction.
	PgxPool() *pgxpool.Pool

	// PgGTD / PgProposal / PgLearning / PgDecision / PgKnowledge / PgPlaybook
	// return concrete *Store handles only when the bundle is Postgres-backed
	// (so callers can WithTx(tx) on a pgx.Tx). They return nil on the SQLite
	// bundle. See the type doc for the future migration path. PgKnowledge /
	// PgPlaybook back internal/proposal's pgAcceptAdapter (the ADR 0003
	// accept-seam contract).
	PgGTD() *gtd.Store
	PgProposal() *proposal.Store
	PgLearning() *learning.Store
	PgDecision() *decision.Store
	PgKnowledge() *knowledge.Store
	PgPlaybook() *playbook.Store

	// SqliteGTD / SqliteProposal / SqliteLearning / SqliteDecision /
	// SqliteKnowledge / SqlitePlaybook return concrete *Store handles only
	// when the bundle is SQLite-backed, so callers can use the *Tx
	// transactional helpers for atomic cross-store writes (e.g. the
	// confirm_proposal accept path for type='decision'). They return nil on
	// the Postgres bundle. SqliteKnowledge / SqlitePlaybook back
	// internal/storage/sqlite's sqliteAcceptAdapter (the ADR 0003 accept-seam
	// contract).
	SqliteGTD() *wbtsqlite.GTDStore
	SqliteProposal() *wbtsqlite.ProposalStore
	SqliteLearning() *wbtsqlite.LearningStore
	SqliteDecision() *wbtsqlite.DecisionStore
	SqliteKnowledge() *wbtsqlite.KnowledgeStore
	SqlitePlaybook() *wbtsqlite.PlaybookStore

	// SqliteDB returns the underlying *wbtsqlite.DB when the bundle is
	// SQLite-backed, or nil for the Postgres bundle. Used by domain stores
	// (e.g. completioncandidate) that need sql.Rows-based list queries
	// through the same connection pool as all other stores.
	SqliteDB() *wbtsqlite.DB
}
