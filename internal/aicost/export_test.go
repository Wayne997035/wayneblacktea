package aicost

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGTestPool hands the package's Postgres test pool to the external test package.
func PGTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return openAICostTestPool(t)
}

// WriteNow writes one ledger row synchronously on Postgres.
func WriteNow(ctx context.Context, pool *pgxpool.Pool, workspaceID *uuid.UUID, p RecordParams) error {
	return newTestRecorder(pool).writeSync(ctx, workspaceID, p)
}
