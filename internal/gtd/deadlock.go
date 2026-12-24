package gtd

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// deadlockSQLState is PostgreSQL's deadlock_detected.
const deadlockSQLState = "40P01"

// IsDeadlockVictim reports whether err, or an error it wraps, is a PostgreSQL error with SQLSTATE 40P01.
//
// [F1224-121] This is the only definition: the MCP delete retry and the PG lock probes both call it, so
// they cannot come to disagree about what a victim is.
func IsDeadlockVictim(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == deadlockSQLState
}
