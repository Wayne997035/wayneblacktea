//go:build integration

package skill_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/skill"
	"github.com/Wayne997035/wayneblacktea/v2/internal/testutil/conformance"
)

func TestSkillTextSearch_Postgres(t *testing.T) { // [F1224-735]
	pool, a, b := openTestPgPool(t), uuid.New(), uuid.New()
	conformance.RunTextSearch(t, textSearchOf(skill.New(pool, &a), skill.New(pool, &b), a, b), "postgres")
}
