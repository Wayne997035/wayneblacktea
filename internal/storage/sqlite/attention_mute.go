package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
	"github.com/google/uuid"
)

// AttentionMuteStore is the SQLite today.MuteStore. The Postgres twin is
// today.PGMuteStore. [F1224-447]
type AttentionMuteStore struct {
	db          *DB
	workspaceID uuid.UUID
}

var _ today.MuteStore = (*AttentionMuteStore)(nil)

// NewAttentionMuteStore returns the store of one workspace; nil means uuid.Nil.
// [F1224-448]
func NewAttentionMuteStore(d *DB, workspaceID *uuid.UUID) *AttentionMuteStore {
	s := &AttentionMuteStore{db: d}
	if workspaceID != nil {
		s.workspaceID = *workspaceID
	}
	return s
}

// ListMutes implements today.MuteStore. [F1224-447] [F1224-448]
func (s *AttentionMuteStore) ListMutes(ctx context.Context) ([]today.Mute, error) {
	rows, err := s.db.SqlConn().QueryContext(ctx, `SELECT mute_key, until, created_at FROM attention_mutes
WHERE workspace_id = ? ORDER BY created_at DESC, mute_key`, s.workspaceID.String())
	if err != nil {
		return nil, errWrap("AttentionMuteStore.ListMutes", err)
	}
	defer func() { _ = rows.Close() }()

	out := []today.Mute{}
	for rows.Next() {
		m, err := scanMute(rows)
		if err != nil {
			return nil, errWrap("AttentionMuteStore.ListMutes", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, errWrap("AttentionMuteStore.ListMutes", err)
	}
	return out, nil
}

func scanMute(rows *sql.Rows) (today.Mute, error) {
	var m today.Mute
	var until sql.NullString
	var createdAt string
	if err := rows.Scan(&m.Key, &until, &createdAt); err != nil {
		return today.Mute{}, fmt.Errorf("scan mute: %w", err)
	}
	if err := rtParseTimePtr(until, &m.Until); err != nil {
		return today.Mute{}, err
	}
	var err error
	m.CreatedAt, err = rtParseTime(createdAt)
	return m, err
}

// PutMute implements today.MuteStore. [F1224-447]
func (s *AttentionMuteStore) PutMute(ctx context.Context, key string, until *time.Time, now time.Time) error {
	err := s.db.ExecContext(ctx, `INSERT INTO attention_mutes (workspace_id, mute_key, until, created_at)
VALUES (?, ?, ?, ?)
ON CONFLICT (workspace_id, mute_key) DO UPDATE SET
    until = excluded.until, created_at = excluded.created_at`,
		s.workspaceID.String(), key, rtTimePtr(until), rtTime(now))
	return errWrap("AttentionMuteStore.PutMute", err)
}

// DeleteMute implements today.MuteStore. [F1224-448]
func (s *AttentionMuteStore) DeleteMute(ctx context.Context, key string) error {
	err := s.db.ExecContext(ctx, `DELETE FROM attention_mutes WHERE workspace_id = ? AND mute_key = ?`,
		s.workspaceID.String(), key)
	return errWrap("AttentionMuteStore.DeleteMute", err)
}

// PruneOlderThan implements today.MuteStore, across workspaces. A NULL until
// never matches the comparison, so mutes without an end stay. [F1224-449]
func (s *AttentionMuteStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.SqlConn().ExecContext(ctx, `DELETE FROM attention_mutes WHERE until < ?`, rtTime(cutoff))
	if err != nil {
		return 0, errWrap("AttentionMuteStore.PruneOlderThan", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, errWrap("AttentionMuteStore.PruneOlderThan", err)
	}
	return n, nil
}
