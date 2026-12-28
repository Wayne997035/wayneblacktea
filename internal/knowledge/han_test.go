package knowledge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/textmatch"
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
		"chinese":            {query: "備份", pairs: []string{"備份"}, full: "備份", want: []byte{1, 2, 3}}, // [F1224-777]
		"both":               {query: "備份 pgx", pairs: []string{"備份"}, full: "pgx", want: []byte{2, 1, 3}},
		"stop and english":   {query: "這是 pgx", full: "pgx", want: []byte{2, 3}},
		"only stop":          {query: "這是", full: "這是", want: []byte{2, 3}},
		"pairs fail":         {query: "備份 pgx", pairs: []string{"備份"}, pairsErr: failed},
		"full text fails":    {query: "備份 pgx", pairs: []string{"備份"}, full: "pgx", fullErr: failed},
		"chinese, it fails":  {query: "備份", pairs: []string{"備份"}, full: "備份", fullErr: failed},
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

// [F1224-793] For nothing but Chinese, an item too long to be compared to its end takes
// the place of one that holds only a part of the query; every other item only gets a
// place that is free.
func TestSearchText_KeepsPlacesForLongItems(t *testing.T) {
	const query = "資料庫備份 還原"
	const part, whole = "資料庫備份", "本週做了資料庫備份與還原演練"
	long := strings.Repeat("字", textmatch.ScanRunes) + " 資料庫備份 還原"
	read := string([]rune(long)[len([]rune(long))-textmatch.ScanRunes:])
	items := func(content string, ids ...byte) []db.KnowledgeItem {
		var out []db.KnowledgeItem
		for _, n := range ids {
			out = append(out, db.KnowledgeItem{ID: uuid.UUID{15: n}, Content: content})
		}
		return out
	}
	five, ten := []byte{1, 2, 3, 4, 5}, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	titled := db.KnowledgeItem{ID: uuid.UUID{15: 2}, Title: whole}
	for name, tc := range map[string]struct {
		limit        int
		found, other []db.KnowledgeItem
		want         []byte
	}{
		"full, one long":           {5, items(part, five...), items(long, 9), []byte{1, 2, 3, 4, 9}},
		"full, more long":          {5, items(part, five...), items(long, 8, 9), []byte{1, 2, 3, 4, 8}},
		"full, as long as is read": {5, items(part, five...), items(read, 9), five},
		"full, short":              {5, items(part, five...), items(whole, 9), five},
		"full, long but found":     {5, append(items(part, 1, 2, 3, 4), items(long, 5)...), items(long, 5), five},
		"full, another long found": {5, append(items(part, 1, 2, 3, 4), items(long, 5)...), items(long, 5, 9), []byte{1, 2, 3, 5, 9}},
		"full, all in a sentence":  {5, items(whole, five...), items(long, 9), five},
		"full, one in a sentence":  {2, append(items(part, 1), items(whole, 2)...), items(long, 9), []byte{2, 9}},
		"full, one in a title":     {2, append(items(part, 1), titled), items(long, 9), []byte{2, 9}},
		"room for all":             {5, items(part, 1), append(items(whole, 8), items(long, 9)...), []byte{1, 9, 8}},
		"room for one":             {5, items(part, 1, 2, 3, 4), append(items(whole, 8), items(long, 9)...), []byte{1, 2, 3, 4, 9}},
		"one place":                {1, items(part, 1), items(long, 9), []byte{1}},
		"a fifth":                  {10, items(part, ten...), items(long, 11, 12, 13), []byte{1, 2, 3, 4, 5, 6, 7, 8, 11, 12}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := SearchText(context.Background(), query, tc.limit,
				func(context.Context, []string, int) ([]db.KnowledgeItem, error) { return tc.found, nil },
				func(context.Context, string, int) ([]db.KnowledgeItem, error) { return tc.other, nil })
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

func TestOrSharedWords(t *testing.T) { // [F1224-738]
	one := []db.KnowledgeItem{{ID: uuid.UUID{15: 1}}}
	other := []db.KnowledgeItem{{ID: uuid.UUID{15: 2}}}
	failed := errors.New("no database")
	for name, tc := range map[string]struct {
		query string
		found []db.KnowledgeItem
		err   error
		words []string // nil when nothing may be looked up
		want  []db.KnowledgeItem
	}{
		"found stays":       {query: "How did we fix the login?", found: one, want: one},
		"nothing found":     {query: "How did we fix the login?", words: []string{"fix", "login"}, want: other},
		"only common words": {query: "How did we get that to work?"},
		"chinese":           {query: "資料庫備份"},
		"chinese and words": {query: "goroutine 為何會洩漏", words: []string{"goroutine"}, want: other},
		"look-up fails":     {query: "login", words: []string{"login"}, err: failed},
	} {
		t.Run(name, func(t *testing.T) {
			var words []string
			got, err := OrSharedWords(context.Background(), tc.query, 7, tc.found,
				func(_ context.Context, w []string, limit int) ([]db.KnowledgeItem, error) {
					if words = w; limit != 7 {
						t.Errorf("limit = %d, want 7", limit)
					}
					return other, tc.err
				})
			if !errors.Is(err, tc.err) || !slices.Equal(words, tc.words) {
				t.Fatalf("looked up %q, %v, want %q, %v", words, err, tc.words, tc.err)
			}
			if tc.err == nil && (len(got) != len(tc.want) || len(got) > 0 && got[0].ID != tc.want[0].ID) {
				t.Errorf("items = %v, want %v", got, tc.want)
			}
		})
	}
}
