package knowledge

import (
	"slices"
	"strings"
	"testing"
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
