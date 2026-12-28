package today

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGMuteStore is the Postgres MuteStore; the SQLite twin is
// sqlite.AttentionMuteStore. [F1224-447]
type PGMuteStore struct {
	pool        *pgxpool.Pool
	workspaceID uuid.UUID
}

var _ MuteStore = (*PGMuteStore)(nil)

// NewPGMuteStore returns the store of one workspace; nil means uuid.Nil.
// [F1224-448]
func NewPGMuteStore(pool *pgxpool.Pool, workspaceID *uuid.UUID) *PGMuteStore {
	s := &PGMuteStore{pool: pool}
	if workspaceID != nil {
		s.workspaceID = *workspaceID
	}
	return s
}

// muteTime is the precision both backends store: UTC milliseconds.
func muteTime(t time.Time) time.Time { return t.UTC().Truncate(time.Millisecond) }

// ListMutes implements MuteStore. Keys compare by byte, as in SQLite.
// [F1224-447] [F1224-448]
func (s *PGMuteStore) ListMutes(ctx context.Context) ([]Mute, error) {
	rows, err := s.pool.Query(ctx, `SELECT mute_key, until, created_at FROM attention_mutes
WHERE workspace_id = $1 ORDER BY created_at DESC, mute_key COLLATE "C"`, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("today: list mutes: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Mute, error) {
		var m Mute
		if err := row.Scan(&m.Key, &m.Until, &m.CreatedAt); err != nil {
			return Mute{}, fmt.Errorf("scan mute: %w", err)
		}
		m.CreatedAt = m.CreatedAt.UTC()
		if m.Until != nil {
			until := m.Until.UTC()
			m.Until = &until
		}
		return m, nil
	})
	if err != nil {
		return nil, fmt.Errorf("today: list mutes: %w", err)
	}
	return out, nil
}

// PutMute implements MuteStore. [F1224-447]
func (s *PGMuteStore) PutMute(ctx context.Context, key string, until *time.Time, now time.Time) error {
	var end *time.Time
	if until != nil {
		t := muteTime(*until)
		end = &t
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO attention_mutes (workspace_id, mute_key, until, created_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (workspace_id, mute_key) DO UPDATE SET
    until = EXCLUDED.until, created_at = EXCLUDED.created_at`,
		s.workspaceID, key, end, muteTime(now))
	if err != nil {
		return fmt.Errorf("today: put mute: %w", err)
	}
	return nil
}

// DeleteMute implements MuteStore. [F1224-448]
func (s *PGMuteStore) DeleteMute(ctx context.Context, key string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM attention_mutes WHERE workspace_id = $1 AND mute_key = $2`,
		s.workspaceID, key)
	if err != nil {
		return fmt.Errorf("today: delete mute: %w", err)
	}
	return nil
}

// PruneOlderThan implements MuteStore, across workspaces. A NULL until never
// matches the comparison, so mutes without an end stay. [F1224-449]
func (s *PGMuteStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM attention_mutes WHERE until < $1`, muteTime(cutoff))
	if err != nil {
		return 0, fmt.Errorf("today: prune mutes: %w", err)
	}
	return tag.RowsAffected(), nil
}
