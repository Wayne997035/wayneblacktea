package gtd_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/jackc/pgx/v5/pgconn"
)

// [F1224-121] One definition of "deadlock victim": SQLSTATE 40P01, matched
// through the %w chain. The codes are spelled out so that a wrong constant in
// the product code cannot agree with itself.
func TestIsDeadlockVictim(t *testing.T) {
	victim := func() error { return &pgconn.PgError{Code: "40P01"} }
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"direct 40P01", victim(), true},
		{"40P01 wrapped once", fmt.Errorf("x: %w", victim()), true},
		{"40P01 wrapped twice", fmt.Errorf("y: %w", fmt.Errorf("x: %w", victim())), true},
		{"lock_not_available", &pgconn.PgError{Code: "55P03"}, false},
		{"serialization_failure", &pgconn.PgError{Code: "40001"}, false},
		{"nil", nil, false},
		{"text only", errors.New("40P01"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := gtd.IsDeadlockVictim(tc.err); got != tc.want {
				t.Errorf("IsDeadlockVictim(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
