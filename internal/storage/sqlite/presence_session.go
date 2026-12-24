package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/presence/store"
	"github.com/google/uuid"
)

// PresenceSessionStore is the SQLite implementation of store.Store. The
// Postgres twin is store.PGStore. The workspace is the one passed per call,
// not the one the DB was opened with.
type PresenceSessionStore struct {
	db *DB
}

var _ store.Store = (*PresenceSessionStore)(nil)

// NewPresenceSessionStore returns a store on an open SQLite DB.
func NewPresenceSessionStore(d *DB) *PresenceSessionStore { return &PresenceSessionStore{db: d} }

// Get implements store.Store. [F1224-390] [F1224-391]
func (s *PresenceSessionStore) Get(ctx context.Context, ws *uuid.UUID, id uuid.UUID) (store.Record, bool, error) {
	out := store.Record{ID: id}
	var turns, runs, updatedAt string
	err := s.db.QueryRowContext(ctx, `SELECT last_seq, summary_json, recent_runs_json, updated_at
FROM presence_sessions WHERE id = ? AND workspace_id IS ?`, id.String(), rtUUIDPtr(ws)).
		Scan(&out.LastSeq, &turns, &runs, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Record{}, false, nil
	}
	if err != nil {
		return store.Record{}, false, errWrap("PresenceSessionStore.Get", err)
	}
	if err := store.Decode(&out, []byte(turns), []byte(runs)); err != nil {
		return store.Record{}, false, errWrap("PresenceSessionStore.Get", err)
	}
	if out.UpdatedAt, err = rtParseTime(updatedAt); err != nil {
		return store.Record{}, false, errWrap("PresenceSessionStore.Get updated_at", err)
	}
	return out, true, nil
}

// Upsert implements store.Store. Both guards sit in the conflict branch so that
// no concurrent writer can slip between a check and the write. [F1224-390]
// [F1224-391] [F1224-392]
func (s *PresenceSessionStore) Upsert(ctx context.Context, ws *uuid.UUID, r store.Record) error {
	now := time.Now()
	turns, runs, updatedAt, err := store.Encode(r, now)
	if err != nil {
		return errWrap("PresenceSessionStore.Upsert", err)
	}
	res, err := s.db.SqlConn().ExecContext(ctx, `INSERT INTO presence_sessions
    (id, workspace_id, last_seq, summary_json, recent_runs_json, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET last_seq = excluded.last_seq, summary_json = excluded.summary_json,
    recent_runs_json = excluded.recent_runs_json, updated_at = excluded.updated_at
WHERE presence_sessions.workspace_id IS ?
  AND presence_sessions.last_seq <= excluded.last_seq`,
		r.ID.String(), rtUUIDPtr(ws), r.LastSeq, turns, runs, rtTime(now), rtTime(updatedAt), rtUUIDPtr(ws))
	if err != nil {
		return errWrap("PresenceSessionStore.Upsert", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return errWrap("PresenceSessionStore.Upsert", err)
	}
	if n > 0 {
		return nil
	}
	// Nothing written: either an older LastSeq or another workspace's row.
	var other bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM presence_sessions
WHERE id = ? AND workspace_id IS NOT ?)`, r.ID.String(), rtUUIDPtr(ws)).Scan(&other); err != nil {
		return errWrap("PresenceSessionStore.Upsert check", err)
	}
	if other {
		return store.ErrOtherWorkspace
	}
	return nil
}

// Delete implements store.Store. [F1224-391]
func (s *PresenceSessionStore) Delete(ctx context.Context, ws *uuid.UUID, id uuid.UUID) error {
	if _, err := s.db.SqlConn().ExecContext(ctx,
		`DELETE FROM presence_sessions WHERE id = ? AND workspace_id IS ?`, id.String(), rtUUIDPtr(ws)); err != nil {
		return errWrap("PresenceSessionStore.Delete", err)
	}
	return nil
}

// PruneOlderThan implements store.Store. [F1224-393]
func (s *PresenceSessionStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.SqlConn().ExecContext(ctx, `DELETE FROM presence_sessions WHERE updated_at < ?`, rtTime(cutoff))
	if err != nil {
		return 0, errWrap("PresenceSessionStore.PruneOlderThan", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, errWrap("PresenceSessionStore.PruneOlderThan", err)
	}
	return n, nil
}
