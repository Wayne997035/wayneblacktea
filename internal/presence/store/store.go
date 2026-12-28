// Package store persists the short summary of a presence conversation so a
// reconnecting page can pick it up again. It holds the types, the Store
// interface and the Postgres implementation; the SQLite twin is
// internal/storage/sqlite.PresenceSessionStore.
//
// Callers redact the text before it gets here. Nothing in this package logs,
// and its errors never carry stored content.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Turn is one summarised exchange.
type Turn struct {
	User      string   `json:"user"`
	Assistant string   `json:"assistant"`
	Proposal  string   `json:"proposal"`
	Notes     []string `json:"notes"`
	// Image says the question carried a picture. The picture itself is never
	// stored. [F1224-536]
	Image bool `json:"image,omitempty"`
	// Unfinished marks the last question when no page was told how its run
	// ended. It has no answer and comes after every other turn. [F1224-789]
	Unfinished bool `json:"unfinished,omitempty"`
}

// RecentRun is the outcome of one finished run.
type RecentRun struct {
	RunID      string    `json:"run_id"`
	Status     string    `json:"status"`
	FinishedAt time.Time `json:"finished_at"`
}

// Record is the stored row of one presence session.
type Record struct {
	ID        uuid.UUID
	LastSeq   int64
	Turns     []Turn
	Runs      []RecentRun
	UpdatedAt time.Time
}

// ErrOtherWorkspace is returned by Upsert when the id belongs to another
// workspace; that row is left as it was.
var ErrOtherWorkspace = errors.New("presence store: session belongs to another workspace")

// Store holds presence session rows. A nil workspace matches only rows with a
// NULL workspace.
type Store interface {
	// Get returns the row whatever its age; expiry is the caller's decision.
	Get(ctx context.Context, ws *uuid.UUID, id uuid.UUID) (Record, bool, error)
	// Upsert writes the whole record. A record whose LastSeq is older than the
	// stored one is dropped without an error.
	Upsert(ctx context.Context, ws *uuid.UUID, r Record) error
	// Delete removes the row; a row of another workspace is left alone.
	Delete(ctx context.Context, ws *uuid.UUID, id uuid.UUID) error
	// PruneOlderThan deletes, across workspaces, rows updated before cutoff.
	PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
}

// Encode returns the column values both backends write for r: the two JSON
// documents ("[]" rather than null when empty) and updated_at in UTC cut to
// milliseconds, taken from now when r.UpdatedAt is zero. [F1224-390]
func Encode(r Record, now time.Time) (turns, runs string, updatedAt time.Time, err error) {
	if len(r.Turns) == 0 {
		r.Turns = []Turn{}
	}
	if len(r.Runs) == 0 {
		r.Runs = []RecentRun{}
	}
	t, err := json.Marshal(r.Turns)
	if err != nil {
		return "", "", time.Time{}, fmt.Errorf("presence store: encode summary: %w", err)
	}
	u, err := json.Marshal(r.Runs)
	if err != nil {
		return "", "", time.Time{}, fmt.Errorf("presence store: encode recent runs: %w", err)
	}
	updatedAt = r.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = now
	}
	return string(t), string(u), updatedAt.UTC().Truncate(time.Millisecond), nil
}

// Decode fills r.Turns and r.Runs from the stored JSON documents. The decoder's
// own message is dropped because it can quote the document. [F1224-390]
func Decode(r *Record, turns, runs []byte) error {
	if json.Unmarshal(turns, &r.Turns) != nil {
		return fmt.Errorf("presence store: corrupt summary of session %s", r.ID)
	}
	if json.Unmarshal(runs, &r.Runs) != nil {
		return fmt.Errorf("presence store: corrupt recent runs of session %s", r.ID)
	}
	return nil
}

// PGStore is the Postgres implementation of Store.
type PGStore struct {
	pool *pgxpool.Pool
}

var _ Store = (*PGStore)(nil)

// NewPGStore returns a store on an open pool.
func NewPGStore(pool *pgxpool.Pool) *PGStore { return &PGStore{pool: pool} }

// Get implements Store. [F1224-390] [F1224-391]
func (s *PGStore) Get(ctx context.Context, ws *uuid.UUID, id uuid.UUID) (Record, bool, error) {
	out := Record{ID: id}
	var turns, runs []byte
	err := s.pool.QueryRow(ctx, `SELECT last_seq, summary_json, recent_runs_json, updated_at
FROM presence_sessions WHERE id = $1 AND workspace_id IS NOT DISTINCT FROM $2`, id, ws).
		Scan(&out.LastSeq, &turns, &runs, &out.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, fmt.Errorf("presence store: get: %w", err)
	}
	if err := Decode(&out, turns, runs); err != nil {
		return Record{}, false, err
	}
	out.UpdatedAt = out.UpdatedAt.UTC()
	return out, true, nil
}

// Upsert implements Store. Both guards sit in the conflict branch so that no
// concurrent writer can slip between a check and the write. [F1224-390]
// [F1224-391] [F1224-392]
func (s *PGStore) Upsert(ctx context.Context, ws *uuid.UUID, r Record) error {
	now := time.Now().UTC().Truncate(time.Millisecond)
	turns, runs, updatedAt, err := Encode(r, now)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO presence_sessions
    (id, workspace_id, last_seq, summary_json, recent_runs_json, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (id) DO UPDATE SET last_seq = excluded.last_seq, summary_json = excluded.summary_json,
    recent_runs_json = excluded.recent_runs_json, updated_at = excluded.updated_at
WHERE presence_sessions.workspace_id IS NOT DISTINCT FROM $2
  AND presence_sessions.last_seq <= excluded.last_seq`,
		r.ID, ws, r.LastSeq, turns, runs, now, updatedAt)
	if err != nil {
		return fmt.Errorf("presence store: upsert: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	// Nothing written: either an older LastSeq or another workspace's row.
	var other bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM presence_sessions
WHERE id = $1 AND workspace_id IS DISTINCT FROM $2)`, r.ID, ws).Scan(&other); err != nil {
		return fmt.Errorf("presence store: upsert check: %w", err)
	}
	if other {
		return ErrOtherWorkspace
	}
	return nil
}

// Delete implements Store. [F1224-391]
func (s *PGStore) Delete(ctx context.Context, ws *uuid.UUID, id uuid.UUID) error {
	if _, err := s.pool.Exec(ctx,
		`DELETE FROM presence_sessions WHERE id = $1 AND workspace_id IS NOT DISTINCT FROM $2`, id, ws); err != nil {
		return fmt.Errorf("presence store: delete: %w", err)
	}
	return nil
}

// PruneOlderThan implements Store. [F1224-393]
func (s *PGStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM presence_sessions WHERE updated_at < $1`, cutoff.UTC())
	if err != nil {
		return 0, fmt.Errorf("presence store: prune: %w", err)
	}
	return tag.RowsAffected(), nil
}
