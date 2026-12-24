package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/sanitize"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// DecisionStore is the SQLite-backed implementation of decision.StoreIface.
type DecisionStore struct {
	db *DB
}

// NewDecisionStore wraps an open DB into a DecisionStore.
func NewDecisionStore(d *DB) *DecisionStore {
	return &DecisionStore{db: d}
}

var _ decision.StoreIface = (*DecisionStore)(nil)

const sqliteMillisLayout = "2006-01-02T15:04:05.000Z"

func sqliteNowMillis() string {
	return time.Now().UTC().Format(sqliteMillisLayout)
}

// decisionsSelectCols lists all columns returned by decision read queries.
// task_id was added in migration 000048; source was added in migration
// 000073; actor_session_id/confirmed_by_human were added in migration
// 000076 (contract layer only — no writer sets non-default values yet).
const decisionsSelectCols = `id, project_id, repo_name, title, context, decision,
	rationale, alternatives, created_at, workspace_id, task_id, source,
	actor_session_id, confirmed_by_human`

func scanDecision(scan func(...any) error) (db.Decision, error) {
	var (
		d                         db.Decision
		idStr                     string
		projectIDNS, repoNS, wsNS sql.NullString
		alternativesNS, createdNS sql.NullString
		taskIDNS                  sql.NullString
		source                    string
		actorSessionNS            sql.NullString
		confirmedByHuman          int64
	)
	err := scan(&idStr, &projectIDNS, &repoNS, &d.Title, &d.Context, &d.Decision,
		&d.Rationale, &alternativesNS, &createdNS, &wsNS, &taskIDNS, &source,
		&actorSessionNS, &confirmedByHuman)
	if err != nil {
		return db.Decision{}, err
	}
	if id, err := uuid.Parse(idStr); err == nil {
		d.ID = id
	}
	d.ProjectID = pgtypeUUID(nsString(projectIDNS))
	d.RepoName = pgtypeText(repoNS.String, repoNS.Valid)
	d.Alternatives = pgtypeText(alternativesNS.String, alternativesNS.Valid)
	d.CreatedAt = parseTimestamptz(createdNS)
	d.WorkspaceID = pgtypeUUID(nsString(wsNS))
	d.TaskID = pgtypeUUID(nsString(taskIDNS))
	d.Source = source
	d.ActorSessionID = pgtypeText(actorSessionNS.String, actorSessionNS.Valid)
	d.ConfirmedByHuman = confirmedByHuman != 0
	return d, nil
}

// Log records a new architectural decision.
// task_id (migration 000048) is stored as nullable TEXT UUID. p.Source is
// validated before write — an invalid Source writes zero rows.
// actor_session_id/confirmed_by_human (migration 000076) round-trip
// whatever the caller set on p — see LogParams's doc comments; this contract
// layer's own callers all currently leave them at zero value.
func (s *DecisionStore) Log(ctx context.Context, p decision.LogParams) (*db.Decision, error) {
	if !p.Source.Valid() {
		return nil, decision.ErrInvalidSource
	}
	// F0911-04: mirrors the 6 checks in internal/decision/store.go:43-60
	// (pgx), same order, same wrap text — SQLite previously wrote rows pgx
	// already rejected. ActorSessionID is deliberately excluded on both
	// backends — see pgx Store.Log's doc comment.
	if err := sanitize.ValidateNoTagNoise(p.Title); err != nil {
		return nil, fmt.Errorf("log_decision: title %w", err)
	}
	if err := sanitize.ValidateNoTagNoise(p.RepoName); err != nil {
		return nil, fmt.Errorf("log_decision: repo_name %w", err)
	}
	// [F0925-29] Same repo name backstop as the pgx Store.Log.
	if !validator.IsValidRepoName(p.RepoName) {
		return nil, fmt.Errorf("log_decision: %w", validator.ErrInvalidRepoName)
	}
	if err := sanitize.ValidateNoTagNoise(p.Rationale); err != nil {
		return nil, fmt.Errorf("log_decision: rationale %w", err)
	}
	if err := sanitize.ValidateNoTagNoise(p.Alternatives); err != nil {
		return nil, fmt.Errorf("log_decision: alternatives %w", err)
	}
	if err := sanitize.ValidateNoTagNoise(p.Context); err != nil {
		return nil, fmt.Errorf("log_decision: context %w", err)
	}
	if err := sanitize.ValidateNoTagNoise(p.Decision); err != nil {
		return nil, fmt.Errorf("log_decision: decision %w", err)
	}
	id := uuid.New()
	const q = `INSERT INTO decisions
		(id, workspace_id, project_id, repo_name, title, context, decision,
		 rationale, alternatives, created_at, task_id, source,
		 actor_session_id, confirmed_by_human)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14)`
	_, err := s.db.conn.ExecContext(ctx, q,
		id.String(), s.db.workspaceArg(), nullStringFromUUID(p.ProjectID),
		nullStringIfEmpty(p.RepoName), p.Title, p.Context, p.Decision, p.Rationale,
		nullStringIfEmpty(p.Alternatives), sqliteNowMillis(), nullStringFromUUID(p.TaskID),
		string(p.Source), nullStringIfEmpty(p.ActorSessionID), boolToInt(p.ConfirmedByHuman))
	if err != nil {
		return nil, errWrap("LogDecision", err)
	}
	return s.decisionByID(ctx, id)
}

// LogTx is the transactional counterpart of Log. It inserts the decision row
// inside the supplied *sql.Tx so the caller (confirm_proposal accept path for
// type='decision') can atomically commit the materialised decision and the
// proposal-resolve in a single transaction. Returns the freshly-generated ID
// on success — callers that want the full row can SELECT it after Commit.
// p.Source is validated before write — an invalid Source writes zero rows.
func (s *DecisionStore) LogTx(ctx context.Context, tx *sql.Tx, p decision.LogParams) (uuid.UUID, error) {
	if !p.Source.Valid() {
		return uuid.UUID{}, decision.ErrInvalidSource
	}
	// F0911-04: same 6 checks as Log, byte-identical wrap text — see its
	// doc comment.
	if err := sanitize.ValidateNoTagNoise(p.Title); err != nil {
		return uuid.UUID{}, fmt.Errorf("log_decision: title %w", err)
	}
	if err := sanitize.ValidateNoTagNoise(p.RepoName); err != nil {
		return uuid.UUID{}, fmt.Errorf("log_decision: repo_name %w", err)
	}
	// [F0925-29] Same repo name backstop as Log.
	if !validator.IsValidRepoName(p.RepoName) {
		return uuid.UUID{}, fmt.Errorf("log_decision: %w", validator.ErrInvalidRepoName)
	}
	if err := sanitize.ValidateNoTagNoise(p.Rationale); err != nil {
		return uuid.UUID{}, fmt.Errorf("log_decision: rationale %w", err)
	}
	if err := sanitize.ValidateNoTagNoise(p.Alternatives); err != nil {
		return uuid.UUID{}, fmt.Errorf("log_decision: alternatives %w", err)
	}
	if err := sanitize.ValidateNoTagNoise(p.Context); err != nil {
		return uuid.UUID{}, fmt.Errorf("log_decision: context %w", err)
	}
	if err := sanitize.ValidateNoTagNoise(p.Decision); err != nil {
		return uuid.UUID{}, fmt.Errorf("log_decision: decision %w", err)
	}
	id := uuid.New()
	const q = `INSERT INTO decisions
		(id, workspace_id, project_id, repo_name, title, context, decision,
		 rationale, alternatives, created_at, task_id, source,
		 actor_session_id, confirmed_by_human)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14)`
	_, err := tx.ExecContext(ctx, q,
		id.String(), s.db.workspaceArg(), nullStringFromUUID(p.ProjectID),
		nullStringIfEmpty(p.RepoName), p.Title, p.Context, p.Decision, p.Rationale,
		nullStringIfEmpty(p.Alternatives), sqliteNowMillis(), nullStringFromUUID(p.TaskID),
		string(p.Source), nullStringIfEmpty(p.ActorSessionID), boolToInt(p.ConfirmedByHuman))
	if err != nil {
		return uuid.UUID{}, errWrap("LogDecisionTx", err)
	}
	return id, nil
}

// ImportDecision inserts a decision row using d's own id/created_at instead
// of generating fresh ones, so decisions that reference a task_id/project_id
// stay linked to the same rows imported by ImportProject/ImportTask. Used by
// cmd/qa-seed. Embedding columns are intentionally left NULL (all nullable) —
// pgvector recall is out of the QA-seed v1 scope; only CRUD-shaped fields
// used by the frontend are copied. Fails (no upsert) on a duplicate id —
// callers MUST import into a fresh database. d.Source is validated before
// write, same as Log/LogTx — the source-of-truth Postgres row is expected to
// already be valid, but this guard doesn't delegate that assumption to the
// DB CHECK constraint (security review round 2, m-1).
func (s *DecisionStore) ImportDecision(ctx context.Context, d db.Decision) error {
	if !decision.Source(d.Source).Valid() {
		return decision.ErrInvalidSource
	}
	// [F0925-29] qa-seed is an automatic writer: a production repo_name that
	// breaks the workspace repo name rule is imported as NULL.
	if d.RepoName.Valid && !validator.IsValidRepoName(d.RepoName.String) {
		d.RepoName = pgtype.Text{}
	}
	const q = `INSERT INTO decisions
		(id, workspace_id, project_id, repo_name, title, context, decision,
		 rationale, alternatives, created_at, task_id, source,
		 actor_session_id, confirmed_by_human)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14)`
	_, err := s.db.conn.ExecContext(ctx, q,
		d.ID.String(), pgUUIDToNullString(d.WorkspaceID), pgUUIDToNullString(d.ProjectID),
		pgTextToNullString(d.RepoName), d.Title, d.Context, d.Decision, d.Rationale,
		pgTextToNullString(d.Alternatives), pgTimestamptzToString(d.CreatedAt),
		pgUUIDToNullString(d.TaskID), d.Source, pgTextToNullString(d.ActorSessionID),
		boolToInt(d.ConfirmedByHuman))
	if err != nil {
		return errWrap("ImportDecision", err)
	}
	return nil
}

// ByRepo returns the most recent decisions for a given repo name, paging
// past the first offset rows. [F1003-10] offset added; ordering (created_at
// DESC, id DESC) was already in place here, mirroring the PG twin's tiebreak
// fix.
func (s *DecisionStore) ByRepo(ctx context.Context, repoName string, limit, offset int32) ([]db.Decision, error) {
	const q = `SELECT ` + decisionsSelectCols + ` FROM decisions
		WHERE repo_name = ?1
		  AND (?2 IS NULL OR workspace_id = ?2)
		ORDER BY created_at DESC, id DESC
		LIMIT ?3
		OFFSET ?4`
	return s.list(ctx, "ByRepo", q, repoName, s.db.workspaceArg(), limit, offset)
}

// All returns the most recent decisions across all repos and projects.
func (s *DecisionStore) All(ctx context.Context, limit int32) ([]db.Decision, error) {
	const q = `SELECT ` + decisionsSelectCols + ` FROM decisions
		WHERE (?1 IS NULL OR workspace_id = ?1)
		ORDER BY created_at DESC, id DESC
		LIMIT ?2`
	return s.list(ctx, "AllDecisions", q, s.db.workspaceArg(), limit)
}

// List returns decisions filtered by p (project XOR repo, plus IncludeAuto).
// Workspace scoping comes from s.db.workspaceArg() (bound at Open time),
// never from p — mirrors the PG Store.List behaviour. Source is filtered
// BEFORE ORDER/LIMIT so the limit isn't consumed by rows that get excluded.
// OFFSET added [F0930-13] — mirrors ListDecisionsFiltered's PG twin
// (sql/queries/decision.sql); p.Offset defaults to 0 (ListParams zero
// value), so existing callers are unaffected.
func (s *DecisionStore) List(ctx context.Context, p decision.ListParams) ([]db.Decision, error) {
	if err := p.Validate(); err != nil {
		return nil, errWrap("List", err)
	}
	const q = `SELECT ` + decisionsSelectCols + ` FROM decisions
		WHERE (?1 IS NULL OR workspace_id = ?1)
		  AND (?2 IS NULL OR project_id = ?2)
		  AND (?3 IS NULL OR repo_name = ?3)
		  AND (?4 OR source = 'manual')
		ORDER BY created_at DESC, id DESC
		LIMIT ?5
		OFFSET ?6`
	return s.list(ctx, "List", q,
		s.db.workspaceArg(), nullStringFromUUID(p.ProjectID), nullStringIfEmpty(p.RepoName),
		p.IncludeAuto, p.Limit, p.Offset)
}

// ByProject returns the most recent decisions for a given project ID,
// paging past the first offset rows. [F1003-10] offset added; same ordering
// contract as ByRepo above.
func (s *DecisionStore) ByProject(ctx context.Context, projectID uuid.UUID, limit, offset int32) ([]db.Decision, error) {
	const q = `SELECT ` + decisionsSelectCols + ` FROM decisions
		WHERE project_id = ?1
		  AND (?2 IS NULL OR workspace_id = ?2)
		ORDER BY created_at DESC, id DESC
		LIMIT ?3
		OFFSET ?4`
	return s.list(ctx, "ByProject", q, projectID.String(), s.db.workspaceArg(), limit, offset)
}

// ByTask returns the most recent decisions for a given task ID.
// Migration 000048 added task_id to the decisions table.
// SECURITY: workspace-scoped.
func (s *DecisionStore) ByTask(ctx context.Context, taskID uuid.UUID, limit int32) ([]db.Decision, error) {
	const q = `SELECT ` + decisionsSelectCols + ` FROM decisions
		WHERE task_id = ?1
		  AND (?2 IS NULL OR workspace_id = ?2)
		ORDER BY created_at DESC, id DESC
		LIMIT ?3`
	return s.list(ctx, "ByTask", q, taskID.String(), s.db.workspaceArg(), limit)
}

// SearchByCosine always returns decision.ErrCosineUnsupported: the SQLite
// decisions table has no embedding column (migration 000020 added it,
// 000026's FK-drop table rebuild never carried it into decisions_new, and it
// has never been restored — see migrations/HISTORICAL_EXCEPTIONS.md and
// migrations/sqlite/000064_embedding_provider_marker.up.sql's comment). This
// method issues no SQL — querying a column that structurally doesn't exist
// would only ever fail with "no such column: embedding", so the failure is
// reported directly as a capability error instead of via a doomed round
// trip to the database. Kept on DecisionStore (rather than removed) because
// decision.StoreIface requires it — callers use errors.Is to detect the
// capability gap and degrade deliberately (e.g. skip semantic recall for
// decisions) rather than treating a nil/empty result as "no data matched".
//
// SECURITY: no query is issued, so there is nothing to scope by
// workspace_id here — this is intentionally a no-op, not a search.
func (s *DecisionStore) SearchByCosine(_ context.Context, _ []float32, _ int) ([]db.Decision, error) {
	return nil, fmt.Errorf("sqlite decision store: %w", decision.ErrCosineUnsupported)
}

func (s *DecisionStore) list(ctx context.Context, op, q string, args ...any) ([]db.Decision, error) {
	rows, err := s.db.conn.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, errWrap(op, err)
	}
	defer func() { _ = rows.Close() }()
	var out []db.Decision
	for rows.Next() {
		d, err := scanDecision(rows.Scan)
		if err != nil {
			return nil, errWrap(op+" scan", err)
		}
		out = append(out, d)
	}
	return out, errWrap(op+" iter", rows.Err())
}

func (s *DecisionStore) decisionByID(ctx context.Context, id uuid.UUID) (*db.Decision, error) {
	const q = `SELECT ` + decisionsSelectCols + ` FROM decisions WHERE id = ?1 LIMIT 1`
	d, err := scanDecision(s.db.conn.QueryRowContext(ctx, q, id.String()).Scan)
	if err != nil {
		return nil, errWrap("decisionByID", err)
	}
	return &d, nil
}

// decisionByIDTx re-reads a decisions row via the still-open tx, mirroring
// decisionByID's query but scanning through tx instead of s.db.conn.
// [F205-02] SQLite serialises all access through a single pooled connection
// (db.go's SetMaxOpenConns(1)) and the accept transaction is holding it, so
// the s.db.conn read decisionByID does would deadlock — same constraint
// KnowledgeStore.getByIDTx documents.
//
// The read is workspace-scoped like the other tx read-backs: a store opened
// with a workspace sees only that workspace's rows. [F1224-105]
func (s *DecisionStore) decisionByIDTx(ctx context.Context, tx *sql.Tx, id uuid.UUID) (*db.Decision, error) {
	const q = `SELECT ` + decisionsSelectCols + ` FROM decisions
		WHERE id = ?1 AND (?2 IS NULL OR workspace_id = ?2) LIMIT 1`
	d, err := scanDecision(tx.QueryRowContext(ctx, q, id.String(), s.db.workspaceArg()).Scan)
	if err != nil {
		return nil, errWrap("decisionByIDTx", err)
	}
	return &d, nil
}
