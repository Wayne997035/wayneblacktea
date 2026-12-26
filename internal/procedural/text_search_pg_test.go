//go:build integration

package procedural_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/procedural"
)

func TestProceduralTextSearch_Postgres(t *testing.T) { // [F1224-734]
	pool, a, b := openTestPgPool(t), uuid.New(), uuid.New()
	runTextSearch(t, procedural.New(pool, &a), procedural.New(pool, &b), "postgres")
}
