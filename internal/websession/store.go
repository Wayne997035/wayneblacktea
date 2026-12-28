package websession

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGStore is the Postgres implementation of Store. The SQLite twin is
// internal/storage/sqlite.WebSessionStore.
type PGStore struct {
	pool *pgxpool.Pool
}

var _ Store = (*PGStore)(nil)

// NewPGStore returns a store on an open pool.
func NewPGStore(pool *pgxpool.Pool) *PGStore { return &PGStore{pool: pool} }

const pgColumns = `id, user_agent, created_at, last_seen_at, expires_at`

// Create implements Store. [F1224-250] [F1224-263]
func (s *PGStore) Create(ctx context.Context, n NewSession, replaceTokenHash string, now time.Time) (Session, error) {
	now = now.UTC()
	out := Session{
		ID: uuid.New(), UserAgent: SanitizeUserAgent(n.UserAgent),
		CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(TTL),
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Session{}, fmt.Errorf("websession: begin: %w", err)
	}
	defer func() {
		if rerr := tx.Rollback(ctx); rerr != nil && !errors.Is(rerr, pgx.ErrTxClosed) {
			slog.Warn("websession: rollback", "err", rerr)
		}
	}()
	if replaceTokenHash != "" {
		if _, err := tx.Exec(ctx, `DELETE FROM web_sessions WHERE token_hash = $1 AND key_fingerprint = $2`,
			replaceTokenHash, n.Fingerprint); err != nil {
			return Session{}, fmt.Errorf("websession: delete replaced: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM web_sessions WHERE key_fingerprint = $1 AND expires_at <= $2`,
		n.Fingerprint, now); err != nil {
		return Session{}, fmt.Errorf("websession: delete expired: %w", err)
	}
	// Keep the newest MaxPerFingerprint-1 so the insert below lands on the cap.
	if _, err := tx.Exec(ctx, `DELETE FROM web_sessions WHERE id IN (
    SELECT id FROM web_sessions WHERE key_fingerprint = $1
    ORDER BY last_seen_at DESC, id DESC OFFSET $2
)`, n.Fingerprint, MaxPerFingerprint-1); err != nil {
		return Session{}, fmt.Errorf("websession: apply cap: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO web_sessions
    (id, token_hash, key_fingerprint, user_agent, created_at, last_seen_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		out.ID, n.TokenHash, n.Fingerprint, out.UserAgent, out.CreatedAt, out.LastSeenAt, out.ExpiresAt); err != nil {
		return Session{}, fmt.Errorf("websession: insert: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Session{}, fmt.Errorf("websession: commit: %w", err)
	}
	return out, nil
}

func scanSession(row pgx.Row) (Session, error) {
	var s Session
	if err := row.Scan(&s.ID, &s.UserAgent, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt); err != nil {
		return Session{}, fmt.Errorf("websession: scan: %w", err)
	}
	s.CreatedAt, s.LastSeenAt, s.ExpiresAt = s.CreatedAt.UTC(), s.LastSeenAt.UTC(), s.ExpiresAt.UTC()
	return s, nil
}

// Lookup implements Store. [F1224-253]
func (s *PGStore) Lookup(ctx context.Context, tokenHash, fingerprint string, now time.Time) (Session, bool, error) {
	out, err := scanSession(s.pool.QueryRow(ctx, `SELECT `+pgColumns+` FROM web_sessions
WHERE token_hash = $1 AND key_fingerprint = $2 AND expires_at > $3`, tokenHash, fingerprint, now.UTC()))
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, false, nil
	}
	if err != nil {
		return Session{}, false, err
	}
	return out, true, nil
}

// Touch implements Store: an UPDATE only, so a deleted row stays deleted.
// [F1224-251] [F1224-252]
func (s *PGStore) Touch(ctx context.Context, id uuid.UUID, now time.Time) (bool, error) {
	now = now.UTC()
	tag, err := s.pool.Exec(ctx, `UPDATE web_sessions SET last_seen_at = $1, expires_at = $2
WHERE id = $3 AND last_seen_at < $4 AND expires_at > $5`,
		now, now.Add(TTL), id, now.Add(-TouchInterval), now)
	if err != nil {
		return false, fmt.Errorf("websession: touch: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// List implements Store. [F1224-257]
func (s *PGStore) List(ctx context.Context, fingerprint string, now time.Time) ([]Session, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+pgColumns+` FROM web_sessions
WHERE key_fingerprint = $1 AND expires_at > $2
ORDER BY last_seen_at DESC, id DESC`, fingerprint, now.UTC())
	if err != nil {
		return nil, fmt.Errorf("websession: list: %w", err)
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("websession: list rows: %w", err)
	}
	return out, nil
}

// Delete implements Store. [F1224-257] [F1224-262]
func (s *PGStore) Delete(ctx context.Context, id uuid.UUID, fingerprint string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM web_sessions WHERE id = $1 AND key_fingerprint = $2`, id, fingerprint)
	if err != nil {
		return false, fmt.Errorf("websession: delete: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// PruneOlderThan implements Store. [F1224-260]
func (s *PGStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM web_sessions WHERE expires_at < $1`, cutoff.UTC())
	if err != nil {
		return 0, fmt.Errorf("websession: prune: %w", err)
	}
	return tag.RowsAffected(), nil
}
