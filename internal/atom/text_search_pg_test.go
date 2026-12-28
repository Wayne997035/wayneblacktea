//go:build integration

package atom_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v3/internal/testutil/conformance"
)

func TestAtomTextSearch_Postgres(t *testing.T) { // [F1224-733]
	store := atom.New(openTestPgPool(t), nil)
	conformance.RunTextSearch(t, textSearchOf(store, uuid.New(), uuid.New()), "postgres")
	checkTag(t, store)
}
