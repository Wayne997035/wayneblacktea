package knowledge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
)

func TestSplitHan(t *testing.T) { // [F1224-710]
	for name, tc := range map[string]struct {
		query string
		pairs []string
		rest  string
	}{
		"overlapping":            {"部署流程", []string{"部署", "署流", "流程"}, ""},
		"no chinese":             {"  how does  X work? ", nil, "  how does  X work? "},
		"stop characters":        {"我的部署", []string{"部署"}, ""},
		"stop in between":        {"備份的還原", []string{"備份", "還原"}, ""},
		"only stop":              {"這是什麼", nil, ""},
		"punctuation parts":      {"備份,還原。測試", []string{"備份", "還原", "測試"}, ""},
		"each once":              {"部署部署", []string{"部署", "署部"}, ""},
		"one character":          {"書呢", []string{"書"}, ""},
		"mixed":                  {"用SQLite跟pgx v5備份", []string{"備份"}, "SQLite pgx v5"},
		"one letter or digit":    {"A 方案第 3 版", []string{"方案", "案第"}, ""},
		"one letter and a comma": {"方案 A, B", []string{"方案"}, ""},
		"only marks left":        {"備份?! -- (還原)", []string{"備份", "還原"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			pairs, rest := splitHan(tc.query)
			if !slices.Equal(pairs, tc.pairs) || rest != tc.rest {
				t.Errorf("got %q and %q, want %q and %q", pairs, rest, tc.pairs, tc.rest)
			}
		})
	}

	var long strings.Builder
	for r := range rune(4000) {
		long.WriteRune('一' + r) // 4,000 different characters
	}
	text := []rune(long.String())
	pairs, _ := splitHan(long.String())
	if len(pairs) != maxHanPairs {
		t.Fatalf("%d pairs, want %d", len(pairs), maxHanPairs)
	}
	if first, last := pairs[0], pairs[len(pairs)-1]; first != string(text[:2]) || last != string(text[len(text)-2:]) {
		t.Errorf("first %q, last %q, want the pairs of both ends", first, last)
	}
}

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
