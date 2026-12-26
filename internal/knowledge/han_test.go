package knowledge

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
)

func TestSearchText(t *testing.T) { // [F1224-711]
	byID := func(n byte) db.KnowledgeItem { return db.KnowledgeItem{ID: uuid.UUID{15: n}} }
	failed := errors.New("no database")
	for name, tc := range map[string]struct {
		query             string
		pairs             []string
		full              string // "" when full-text search must not run
		pairsErr, fullErr error
		want              []byte
	}{
		"english as written": {query: " slow  query ", full: " slow  query ", want: []byte{2, 3}},
		"chinese":            {query: "備份", pairs: []string{"備份"}, want: []byte{1, 2}},
		"both":               {query: "備份 pgx", pairs: []string{"備份"}, full: "pgx", want: []byte{2, 1, 3}},
		"stop and english":   {query: "這是 pgx", full: "pgx", want: []byte{2, 3}},
		"only stop":          {query: "這是", full: "這是", want: []byte{2, 3}},
		"pairs fail":         {query: "備份 pgx", pairs: []string{"備份"}, pairsErr: failed},
		"full text fails":    {query: "備份 pgx", pairs: []string{"備份"}, full: "pgx", fullErr: failed},
	} {
		t.Run(name, func(t *testing.T) {
			var pairs []string
			full := ""
			got, err := SearchText(context.Background(), tc.query, 10,
				func(_ context.Context, p []string, _ int) ([]db.KnowledgeItem, error) {
					pairs = p
					return []db.KnowledgeItem{byID(1), byID(2)}, tc.pairsErr
				},
				func(_ context.Context, q string, _ int) ([]db.KnowledgeItem, error) {
					full = q
					return []db.KnowledgeItem{byID(2), byID(3)}, tc.fullErr
				})
			if !slices.Equal(pairs, tc.pairs) || full != tc.full {
				t.Errorf("searched %q and %q, want %q and %q", pairs, full, tc.pairs, tc.full)
			}
			if tc.pairsErr != nil || tc.fullErr != nil {
				if !errors.Is(err, failed) || got != nil {
					t.Errorf("got %v and %v, want only the error", got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("SearchText: %v", err)
			}
			var ids []byte
			for _, it := range got {
				ids = append(ids, it.ID[15])
			}
			if !slices.Equal(ids, tc.want) {
				t.Errorf("items = %v, want %v", ids, tc.want)
			}
		})
	}
}
