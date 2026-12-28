package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v3/internal/likeescape"
	"github.com/Wayne997035/wayneblacktea/v3/internal/textmatch"
	"github.com/google/uuid"
)

// AtomStore is the SQLite-backed implementation of atom.StoreIface.
type AtomStore struct {
	db *DB
}

// NewAtomStore wraps an open DB into an AtomStore.
func NewAtomStore(d *DB) *AtomStore {
	return &AtomStore{db: d}
}

// Compile-time guarantee against drift from atom.StoreIface.
var _ atom.StoreIface = (*AtomStore)(nil)

const atomSelectCols = `id, workspace_id, parent_table, parent_id, content, keywords, tags, created_at, digest_status`

const (
	maxTraverseDepth = 5
	maxTraverseAtoms = 50
)

type atomRawRow struct {
	idStr          string
	wsIDNS         sql.NullString
	parentTable    string
	parentIDStr    string
	content        string
	keywordsStr    string
	tagsStr        string
	createdNS      sql.NullString
	digestStatusNS sql.NullString
}

func scanAtomRow(scan func(...any) error) (atom.Atom, error) {
	var r atomRawRow
	err := scan(
		&r.idStr,
		&r.wsIDNS,
		&r.parentTable,
		&r.parentIDStr,
		&r.content,
		&r.keywordsStr,
		&r.tagsStr,
		&r.createdNS,
		&r.digestStatusNS,
	)
	if err != nil {
		return atom.Atom{}, err
	}
	return parseAtomRow(r), nil
}

func parseAtomRow(r atomRawRow) atom.Atom {
	a := atom.Atom{
		ParentTable: r.parentTable,
		Content:     r.content,
	}
	if id, err := uuid.Parse(r.idStr); err == nil {
		a.ID = id
	}
	if r.wsIDNS.Valid {
		if id, err := uuid.Parse(r.wsIDNS.String); err == nil {
			a.WorkspaceID = &id
		}
	}
	if id, err := uuid.Parse(r.parentIDStr); err == nil {
		a.ParentID = id
	}
	if t := parseTimestamptz(r.createdNS); t.Valid {
		a.CreatedAt = t.Time
	}
	if r.digestStatusNS.Valid && r.digestStatusNS.String != "" {
		s := r.digestStatusNS.String
		a.DigestStatus = &s
	}
	a.Keywords = parseStringSliceSQLite(r.keywordsStr)
	a.Tags = parseStringSliceSQLite(r.tagsStr)
	return a
}

// AddAtom inserts a new atom and returns the persisted record.
func (s *AtomStore) AddAtom(ctx context.Context, p atom.AddAtomParams) (*atom.Atom, error) {
	id := uuid.New()
	keywords := encodeStrings(p.Keywords)
	tags := encodeStrings(p.Tags)
	now := nowRFC3339()

	const q = `INSERT INTO memory_atoms
		(id, workspace_id, parent_table, parent_id, content, keywords, tags, created_at)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)`
	_, err := s.db.conn.ExecContext(
		ctx, q,
		id.String(),
		nullStringFromUUID(p.WorkspaceID), // use caller-supplied workspace (reviewer minor)
		p.ParentTable,
		p.ParentID.String(),
		p.Content,
		keywords,
		tags,
		now,
	)
	if err != nil {
		return nil, errWrap("AtomStore.AddAtom", err)
	}
	return s.getByID(ctx, id)
}

// AddLink inserts a directed link. INSERT OR IGNORE makes it idempotent.
func (s *AtomStore) AddLink(ctx context.Context, p atom.AddLinkParams) error {
	const q = `INSERT OR IGNORE INTO memory_links
		(from_atom_id, to_atom_id, link_type, confidence)
		VALUES (?1, ?2, ?3, ?4)`
	_, err := s.db.conn.ExecContext(
		ctx, q,
		p.FromAtomID.String(),
		p.ToAtomID.String(),
		p.LinkType,
		p.Confidence,
	)
	if err != nil {
		return errWrap("AtomStore.AddLink", err)
	}
	return nil
}

// ListByParent returns all atoms for a given parent table + id.
func (s *AtomStore) ListByParent(ctx context.Context, parentTable string, parentID uuid.UUID) ([]atom.Atom, error) {
	const q = `SELECT ` + atomSelectCols + ` FROM memory_atoms
		WHERE parent_table = ?1
		  AND parent_id = ?2
		ORDER BY created_at ASC`
	rows, err := s.db.conn.QueryContext(ctx, q, parentTable, parentID.String())
	if err != nil {
		return nil, errWrap("AtomStore.ListByParent", err)
	}
	defer func() { _ = rows.Close() }()

	var out []atom.Atom
	for rows.Next() {
		a, err := scanAtomRow(rows.Scan)
		if err != nil {
			return nil, errWrap("AtomStore.ListByParent scan", err)
		}
		out = append(out, a)
	}
	return out, errWrap("AtomStore.ListByParent iter", rows.Err())
}

// Traverse performs iterative BFS from startAtomID up to min(depth, 5) hops.
func (s *AtomStore) Traverse(ctx context.Context, startAtomID uuid.UUID, depth int) (*atom.TraverseResult, error) {
	if depth > maxTraverseDepth {
		depth = maxTraverseDepth
	}
	if depth < 1 {
		depth = 1
	}

	visited := make(map[uuid.UUID]bool)
	queue := []uuid.UUID{startAtomID}
	visited[startAtomID] = true

	result := &atom.TraverseResult{
		Atoms: make([]atom.Atom, 0),
		Links: make([]atom.Link, 0),
	}

	for hop := 0; hop < depth && len(queue) > 0 && len(result.Atoms) < maxTraverseAtoms; hop++ {
		nextQueue, err := s.traverseHop(ctx, queue, result, visited)
		if err != nil {
			return nil, err
		}
		queue = nextQueue
	}

	// Fetch remaining queued atoms from last hop.
	for _, atomID := range queue {
		if len(result.Atoms) >= maxTraverseAtoms {
			break
		}
		a, err := s.getByID(ctx, atomID)
		if err != nil {
			continue
		}
		result.Atoms = append(result.Atoms, *a)
	}

	return result, nil
}

// traverseHop processes one BFS level, returning the next-level queue.
func (s *AtomStore) traverseHop(
	ctx context.Context,
	queue []uuid.UUID,
	result *atom.TraverseResult,
	visited map[uuid.UUID]bool,
) ([]uuid.UUID, error) {
	nextQueue := make([]uuid.UUID, 0)
	for _, atomID := range queue {
		if len(result.Atoms) >= maxTraverseAtoms {
			break
		}
		a, err := s.getByID(ctx, atomID)
		if err != nil {
			continue
		}
		result.Atoms = append(result.Atoms, *a)

		links, err := s.linksFrom(ctx, atomID)
		if err != nil {
			return nil, fmt.Errorf("traverse links from %s: %w", atomID, err)
		}
		for _, l := range links {
			result.Links = append(result.Links, l)
			if !visited[l.ToAtomID] && len(result.Atoms)+len(nextQueue) < maxTraverseAtoms {
				visited[l.ToAtomID] = true
				nextQueue = append(nextQueue, l.ToAtomID)
			}
		}
	}
	return nextQueue, nil
}

// Search returns atoms whose content, keywords, or tags match query (LIKE).
func (s *AtomStore) Search(ctx context.Context, workspaceID *uuid.UUID, query string, limit int) ([]atom.Atom, error) {
	if limit <= 0 {
		limit = 10
	}

	pattern := "%" + likeescape.Escape(query) + "%"
	var wsArg any
	if workspaceID != nil {
		wsArg = workspaceID.String()
	}

	q := `SELECT ` + atomSelectCols + ` FROM memory_atoms
		WHERE (?1 IS NULL OR workspace_id = ?1)
		  AND (content LIKE ?2 ESCAPE '\' OR keywords LIKE ?2 ESCAPE '\' OR tags LIKE ?2 ESCAPE '\')
		ORDER BY created_at DESC
		LIMIT ?3`
	return s.searchRows(ctx, q, wsArg, pattern, limit)
}

// atomTextSource mirrors textSource in internal/atom. [F1224-733]
var atomTextSource = textmatch.Source{
	Table: "memory_atoms", Title: "lower(t.keywords || ' ' || t.tags)",
	Body: "lower(substr(t.content, 1, ?2))", Strength: textmatch.NoStrength, Where: "true",
}

// SearchText returns the atoms that share the most with text, best first. A
// text without a term to look up is searched as Search does. [F1224-733]
func (s *AtomStore) SearchText(ctx context.Context, workspaceID *uuid.UUID, text string, limit int) ([]atom.Atom, error) {
	terms := textmatch.Terms(text)
	if len(terms) == 0 {
		return s.Search(ctx, workspaceID, text, limit)
	}
	if limit <= 0 {
		limit = 10
	}
	var wsArg any
	if workspaceID != nil {
		wsArg = workspaceID.String()
	}
	ids, idList, err := s.db.findByTerms(ctx, atomTextSource, terms, wsArg, limit)
	if err != nil {
		return nil, err
	}
	atoms, err := s.searchRows(ctx, `SELECT `+atomSelectCols+` FROM memory_atoms
		WHERE id IN (SELECT value FROM json_each(?1)) AND (?2 IS NULL OR workspace_id = ?2)`, idList, wsArg)
	if err != nil {
		return nil, err
	}
	return textmatch.InOrder(ids, atoms, func(a atom.Atom) uuid.UUID { return a.ID }), nil
}

// searchRows runs a query that selects atomSelectCols.
func (s *AtomStore) searchRows(ctx context.Context, q string, args ...any) ([]atom.Atom, error) {
	rows, err := s.db.conn.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, errWrap("AtomStore.Search", err)
	}
	defer func() { _ = rows.Close() }()

	var out []atom.Atom
	for rows.Next() {
		a, err := scanAtomRow(rows.Scan)
		if err != nil {
			return nil, errWrap("AtomStore.Search scan", err)
		}
		out = append(out, a)
	}
	return out, errWrap("AtomStore.Search iter", rows.Err())
}

// SetDigestStatus updates the digest_status and optional error_msg for a
// single atom. status is validated against the five-value enum
// (internal/atom/digest_status.go) before the UPDATE is sent — mirrors the
// Postgres Store's validation so both backends reject the same invalid
// values identically (PG/SQLite parity).
func (s *AtomStore) SetDigestStatus(ctx context.Context, id uuid.UUID, status string, errMsg string) error {
	if !atom.IsValidDigestStatus(status) {
		return fmt.Errorf("%w: %q", atom.ErrInvalidDigestStatus, status)
	}
	const q = `UPDATE memory_atoms SET digest_status = ?, error_msg = ? WHERE id = ?`
	_, err := s.db.conn.ExecContext(ctx, q, status, errMsg, id.String())
	if err != nil {
		return errWrap("AtomStore.SetDigestStatus", err)
	}
	return nil
}

// CountByDigestStatus counts atoms with the given digest_status, optionally scoped to a workspace.
func (s *AtomStore) CountByDigestStatus(ctx context.Context, workspaceID *uuid.UUID, status string) (int64, error) {
	var wsArg any
	if workspaceID != nil {
		wsArg = workspaceID.String()
	}
	const q = `SELECT COUNT(*) FROM memory_atoms WHERE (?1 IS NULL OR workspace_id = ?1) AND digest_status = ?2`
	var n int64
	if err := s.db.conn.QueryRowContext(ctx, q, wsArg, status).Scan(&n); err != nil {
		return 0, errWrap("AtomStore.CountByDigestStatus", err)
	}
	return n, nil
}

// ListByDigestStatus returns up to limit atoms with the given digest_status,
// ordered by created_at ASC. Mirrors the CountByDigestStatus query shape.
func (s *AtomStore) ListByDigestStatus(ctx context.Context, workspaceID *uuid.UUID, status string, limit int) ([]atom.Atom, error) {
	var wsArg any
	if workspaceID != nil {
		wsArg = workspaceID.String()
	}
	const q = `SELECT ` + atomSelectCols + ` FROM memory_atoms
		WHERE (?1 IS NULL OR workspace_id = ?1)
		  AND digest_status = ?2
		ORDER BY created_at ASC
		LIMIT ?3`
	rows, err := s.db.conn.QueryContext(ctx, q, wsArg, status, limit)
	if err != nil {
		return nil, errWrap("AtomStore.ListByDigestStatus", err)
	}
	defer func() { _ = rows.Close() }()

	var out []atom.Atom
	for rows.Next() {
		a, err := scanAtomRow(rows.Scan)
		if err != nil {
			return nil, errWrap("AtomStore.ListByDigestStatus scan", err)
		}
		out = append(out, a)
	}
	return out, errWrap("AtomStore.ListByDigestStatus iter", rows.Err())
}

// CountTotal returns the total number of atoms scoped to the given workspace.
func (s *AtomStore) CountTotal(ctx context.Context, workspaceID *uuid.UUID) (int64, error) {
	var wsArg any
	if workspaceID != nil {
		wsArg = workspaceID.String()
	}
	const q = `SELECT COUNT(*) FROM memory_atoms WHERE (?1 IS NULL OR workspace_id = ?1)`
	var n int64
	if err := s.db.conn.QueryRowContext(ctx, q, wsArg).Scan(&n); err != nil {
		return 0, errWrap("AtomStore.CountTotal", err)
	}
	return n, nil
}

func (s *AtomStore) getByID(ctx context.Context, id uuid.UUID) (*atom.Atom, error) {
	// M3: workspace predicate prevents cross-tenant atom access in future multi-tenant mode.
	const q = `SELECT ` + atomSelectCols + ` FROM memory_atoms
		WHERE id = ?1
		  AND (?2 IS NULL OR workspace_id = ?2)
		LIMIT 1`
	row := s.db.conn.QueryRowContext(ctx, q, id.String(), s.db.workspaceArg())
	a, err := scanAtomRow(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, atom.ErrNotFound
	}
	if err != nil {
		return nil, errWrap("AtomStore.getByID", err)
	}
	return &a, nil
}

func (s *AtomStore) linksFrom(ctx context.Context, fromID uuid.UUID) ([]atom.Link, error) {
	// M3: JOIN ensures BFS cannot traverse into atoms owned by other workspaces.
	const q = `SELECT ml.from_atom_id, ml.to_atom_id, ml.link_type, ml.confidence, ml.created_at
		FROM memory_links ml
		JOIN memory_atoms ma ON ma.id = ml.to_atom_id
		WHERE ml.from_atom_id = ?1
		  AND (?2 IS NULL OR ma.workspace_id = ?2)`
	rows, err := s.db.conn.QueryContext(ctx, q, fromID.String(), s.db.workspaceArg())
	if err != nil {
		return nil, errWrap("AtomStore.linksFrom", err)
	}
	defer func() { _ = rows.Close() }()

	var out []atom.Link
	for rows.Next() {
		var (
			l         atom.Link
			fromStr   string
			toStr     string
			createdNS sql.NullString
		)
		if err := rows.Scan(&fromStr, &toStr, &l.LinkType, &l.Confidence, &createdNS); err != nil {
			return nil, errWrap("AtomStore.linksFrom scan", err)
		}
		if id, err := uuid.Parse(fromStr); err == nil {
			l.FromAtomID = id
		}
		if id, err := uuid.Parse(toStr); err == nil {
			l.ToAtomID = id
		}
		if t := parseTimestamptz(createdNS); t.Valid {
			l.CreatedAt = t.Time
		}
		out = append(out, l)
	}
	return out, errWrap("AtomStore.linksFrom iter", rows.Err())
}

// PruneAtoms hard-deletes memory_atoms rows older than cutoff. Called by the
// daily decay pruner to enforce the 90-day TTL.
// Link rows referencing pruned atoms are deleted first inside a transaction
// (no FK cascade per project red-line #9; referential integrity enforced in code).
func (s *AtomStore) PruneAtoms(ctx context.Context, cutoff time.Time) (int64, error) {
	cutoffStr := cutoff.UTC().Format("2006-01-02T15:04:05.000Z07:00")

	tx, err := s.db.conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("pruning atoms begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	const deleteLinks = `
		DELETE FROM memory_links
		WHERE from_atom_id IN (SELECT id FROM memory_atoms WHERE created_at < ?)
		   OR to_atom_id   IN (SELECT id FROM memory_atoms WHERE created_at < ?)`
	if _, err := tx.ExecContext(ctx, deleteLinks, cutoffStr, cutoffStr); err != nil {
		return 0, fmt.Errorf("pruning atom links: %w", err)
	}

	const deleteAtoms = `DELETE FROM memory_atoms WHERE created_at < ?`
	result, err := tx.ExecContext(ctx, deleteAtoms, cutoffStr)
	if err != nil {
		return 0, fmt.Errorf("pruning atoms: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("pruning atoms commit: %w", err)
	}

	n, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("pruning atoms rows affected: %w", err)
	}
	return n, nil
}
