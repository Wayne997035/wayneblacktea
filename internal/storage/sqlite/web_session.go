package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/websession"
	"github.com/google/uuid"
)

// WebSessionStore is the SQLite implementation of websession.Store. The
// Postgres twin is websession.PGStore. Timestamps are fixed-width TEXT, so
// string comparison equals time order.
type WebSessionStore struct {
	db *DB
}

var _ websession.Store = (*WebSessionStore)(nil)

// NewWebSessionStore returns a store on an open SQLite DB.
func NewWebSessionStore(d *DB) *WebSessionStore { return &WebSessionStore{db: d} }

const webSessionColumns = `id, user_agent, created_at, last_seen_at, expires_at`

// Create implements websession.Store. [F1224-250] [F1224-263]
func (s *WebSessionStore) Create(
	ctx context.Context, n websession.NewSession, replaceTokenHash string, now time.Time,
) (websession.Session, error) {
	now = now.UTC().Truncate(time.Millisecond)
	out := websession.Session{
		ID: uuid.New(), UserAgent: websession.SanitizeUserAgent(n.UserAgent),
		CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(websession.TTL),
	}
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return websession.Session{}, errWrap("WebSessionStore.Create", err)
	}
	defer func() {
		if rerr := tx.Rollback(); rerr != nil && !errors.Is(rerr, sql.ErrTxDone) {
			slog.Warn("websession: rollback", "err", rerr)
		}
	}()
	if replaceTokenHash != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM web_sessions WHERE token_hash = ? AND key_fingerprint = ?`,
			replaceTokenHash, n.Fingerprint); err != nil {
			return websession.Session{}, errWrap("WebSessionStore.Create replaced", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM web_sessions WHERE key_fingerprint = ? AND expires_at <= ?`,
		n.Fingerprint, rtTime(now)); err != nil {
		return websession.Session{}, errWrap("WebSessionStore.Create expired", err)
	}
	// Keep the newest MaxPerFingerprint-1 so the insert below lands on the cap.
	if _, err := tx.ExecContext(ctx, `DELETE FROM web_sessions WHERE id IN (
    SELECT id FROM web_sessions WHERE key_fingerprint = ?
    ORDER BY last_seen_at DESC, id DESC LIMIT -1 OFFSET ?
)`, n.Fingerprint, websession.MaxPerFingerprint-1); err != nil {
		return websession.Session{}, errWrap("WebSessionStore.Create cap", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO web_sessions
    (id, token_hash, key_fingerprint, user_agent, created_at, last_seen_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
		out.ID.String(), n.TokenHash, n.Fingerprint, out.UserAgent,
		rtTime(out.CreatedAt), rtTime(out.LastSeenAt), rtTime(out.ExpiresAt)); err != nil {
		return websession.Session{}, errWrap("WebSessionStore.Create insert", err)
	}
	if err := tx.Commit(); err != nil {
		return websession.Session{}, errWrap("WebSessionStore.Create commit", err)
	}
	return out, nil
}

func scanWebSession(row interface{ Scan(...any) error }) (websession.Session, error) {
	var (
		out                              websession.Session
		id, created, lastSeen, expiresAt string
	)
	if err := row.Scan(&id, &out.UserAgent, &created, &lastSeen, &expiresAt); err != nil {
		return websession.Session{}, errWrap("scan web session", err)
	}
	var err error
	if out.ID, err = uuid.Parse(id); err != nil {
		return websession.Session{}, errWrap("parse web session id", err)
	}
	if out.CreatedAt, err = rtParseTime(created); err != nil {
		return websession.Session{}, errWrap("parse web session created_at", err)
	}
	if out.LastSeenAt, err = rtParseTime(lastSeen); err != nil {
		return websession.Session{}, errWrap("parse web session last_seen_at", err)
	}
	if out.ExpiresAt, err = rtParseTime(expiresAt); err != nil {
		return websession.Session{}, errWrap("parse web session expires_at", err)
	}
	return out, nil
}

// Lookup implements websession.Store. [F1224-253]
func (s *WebSessionStore) Lookup(
	ctx context.Context, tokenHash, fingerprint string, now time.Time,
) (websession.Session, bool, error) {
	out, err := scanWebSession(s.db.QueryRowContext(ctx, `SELECT `+webSessionColumns+` FROM web_sessions
WHERE token_hash = ? AND key_fingerprint = ? AND expires_at > ?`, tokenHash, fingerprint, rtTime(now)))
	if errors.Is(err, sql.ErrNoRows) {
		return websession.Session{}, false, nil
	}
	if err != nil {
		return websession.Session{}, false, errWrap("WebSessionStore.Lookup", err)
	}
	return out, true, nil
}

// Touch implements websession.Store: an UPDATE only, so a deleted row stays
// deleted. [F1224-251] [F1224-252]
func (s *WebSessionStore) Touch(ctx context.Context, id uuid.UUID, now time.Time) (bool, error) {
	res, err := s.db.SqlConn().ExecContext(ctx, `UPDATE web_sessions SET last_seen_at = ?, expires_at = ?
WHERE id = ? AND last_seen_at < ? AND expires_at > ?`,
		rtTime(now), rtTime(now.Add(websession.TTL)), id.String(),
		rtTime(now.Add(-websession.TouchInterval)), rtTime(now))
	if err != nil {
		return false, errWrap("WebSessionStore.Touch", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, errWrap("WebSessionStore.Touch", err)
	}
	return n == 1, nil
}

// List implements websession.Store. [F1224-257]
func (s *WebSessionStore) List(ctx context.Context, fingerprint string, now time.Time) ([]websession.Session, error) {
	rows, err := s.db.SqlConn().QueryContext(ctx, `SELECT `+webSessionColumns+` FROM web_sessions
WHERE key_fingerprint = ? AND expires_at > ?
ORDER BY last_seen_at DESC, id DESC`, fingerprint, rtTime(now))
	if err != nil {
		return nil, errWrap("WebSessionStore.List", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			slog.Warn("websession: close rows", "err", cerr)
		}
	}()
	out := []websession.Session{}
	for rows.Next() {
		sess, err := scanWebSession(rows)
		if err != nil {
			return nil, errWrap("WebSessionStore.List", err)
		}
		out = append(out, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, errWrap("WebSessionStore.List", err)
	}
	return out, nil
}

// Delete implements websession.Store. [F1224-257] [F1224-262]
func (s *WebSessionStore) Delete(ctx context.Context, id uuid.UUID, fingerprint string) (bool, error) {
	res, err := s.db.SqlConn().ExecContext(ctx,
		`DELETE FROM web_sessions WHERE id = ? AND key_fingerprint = ?`, id.String(), fingerprint)
	if err != nil {
		return false, errWrap("WebSessionStore.Delete", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, errWrap("WebSessionStore.Delete", err)
	}
	return n == 1, nil
}

// PruneOlderThan implements websession.Store. [F1224-260]
func (s *WebSessionStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.SqlConn().ExecContext(ctx, `DELETE FROM web_sessions WHERE expires_at < ?`, rtTime(cutoff))
	if err != nil {
		return 0, errWrap("WebSessionStore.PruneOlderThan", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, errWrap("WebSessionStore.PruneOlderThan", err)
	}
	return n, nil
}
