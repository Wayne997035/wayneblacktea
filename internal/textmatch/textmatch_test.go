package textmatch

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSplit(t *testing.T) { // [F1224-710] [F1224-730]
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
		"wide symbols":           {"pgx～備份，SQL＝SQLite", []string{"備份"}, "pgx SQL SQLite"},
	} {
		t.Run(name, func(t *testing.T) {
			pairs, rest := Split(tc.query)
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
	pairs, _ := Split(long.String())
	if len(pairs) != maxTerms {
		t.Fatalf("%d pairs, want %d", len(pairs), maxTerms)
	}
	if first, last := pairs[0], pairs[len(pairs)-1]; first != string(text[:2]) || last != string(text[len(text)-2:]) {
		t.Errorf("first %q, last %q, want the pairs of both ends", first, last)
	}
}

// [F1224-786] Whole documents get searched for too.
func TestWords_LongText(t *testing.T) {
	var text strings.Builder
	for i := range 100_000 {
		fmt.Fprintf(&text, "w%06d ", i)
	}
	start := time.Now()
	words := Words(text.String() + text.String())
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("took %v", took)
	}
	if len(words) != maxTerms || words[0] != "w000000" || words[31] != "w000031" ||
		words[32] != "w099968" || words[63] != "w099999" {
		t.Errorf("words = %q, want the first 32 and the last 32, each once", words)
	}
}

func TestTerms(t *testing.T) { // [F1224-731]
	for name, tc := range map[string]struct {
		text string
		want []string
	}{
		"english sentence":    {"How did we fix the Login page?", []string{"fix", "login", "page"}},
		"chinese and english": {"Railway 的部署怎麼做", []string{"部署", "railway"}},
		"joined words":        {"run search_knowledge in w4-capability", []string{"run", "search", "knowledge", "capability"}},
		"each once":           {"Page page PAGE", []string{"page"}},
		"two letters":         {"go db", nil},
		"only stop words":     {"What about that?", nil},
		"no topic":            {"How does this work?", nil},
		"asking again":        {"Can you please try that again?", nil},
		"nothing":             {"", nil},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Terms(tc.text); !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
	var long strings.Builder
	for i := range 500 {
		fmt.Fprintf(&long, "word%d ", i)
	}
	got := Terms(long.String())
	if len(got) != maxTerms || got[0] != "word0" || got[len(got)-1] != "word499" {
		t.Errorf("%d terms %.3q, want %d from both ends", len(got), got, maxTerms)
	}
}

func TestRank(t *testing.T) { // [F1224-712] [F1224-730]
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	fresh, old := now.Add(-time.Hour), now.AddDate(-2, 0, 0)
	hit := func(title, body []int, runes int, seen time.Time) Hit {
		return Hit{
			Title: title, Body: body, BodyRunes: runes, Importance: 0.5, BaseLambda: 0.1,
			SeenAt: seen, CreatedAt: old, Items: 100, AvgRunes: 500,
		}
	}
	created := func(h Hit, at time.Time) Hit { h.CreatedAt = at; return h }
	empty := func(h Hit) Hit { h.AvgRunes = 0; return h }
	for name, tc := range map[string]struct {
		hits []Hit
		want []int
	}{
		"title before content": {[]Hit{hit(nil, []int{0}, 1, fresh), hit([]int{0}, nil, 500, fresh)}, []int{1, 0}},
		"short before long":    {[]Hit{hit(nil, []int{0, 1}, 5000, fresh), hit(nil, []int{0, 1}, 100, fresh)}, []int{1, 0}},
		"rare before common": {[]Hit{
			hit(nil, []int{0, 1}, 500, fresh), hit(nil, []int{0, 1}, 500, fresh.Add(-time.Minute)),
			hit(nil, []int{0, 1}, 500, fresh.Add(-2*time.Minute)), hit(nil, []int{0, 2}, 500, fresh.Add(-time.Hour)),
		}, []int{3, 0, 1, 2}},
		"used lately first":       {[]Hit{hit(nil, []int{0}, 500, old), hit(nil, []int{0}, 500, fresh)}, []int{1, 0}},
		"then the newer":          {[]Hit{hit(nil, []int{0}, 500, fresh), created(hit(nil, []int{0}, 500, fresh), fresh)}, []int{1, 0}},
		"old match before weaker": {[]Hit{hit(nil, []int{0, 1}, 500, fresh), hit([]int{0, 1, 2}, []int{0, 1, 2}, 500, old)}, []int{1, 0}},
		"one of many pairs":       {[]Hit{hit(nil, []int{0, 1, 2, 3}, 500, fresh), hit([]int{0}, []int{0}, 10, fresh)}, []int{0}},
		"long content is kept":    {[]Hit{hit([]int{0}, []int{0}, 10, fresh), hit(nil, []int{0}, 20000, fresh)}, []int{0, 1}},
		"nothing":                 {nil, nil},
		// without a length to compare with, the scores still tell the hits apart
		"every content empty": {[]Hit{
			empty(hit([]int{0, 1, 2}, nil, 0, fresh)), empty(created(hit([]int{0, 1}, nil, 0, fresh), fresh)),
		}, []int{0, 1}},
	} {
		t.Run(name, func(t *testing.T) {
			for i := range tc.hits {
				tc.hits[i].ID = uuid.UUID{15: byte(i + 1)}
			}
			var got []int
			for _, id := range Rank(tc.hits, now, 10) {
				got = append(got, int(id[15])-1)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("order = %v, want %v", got, tc.want)
			}
			if n := len(Rank(tc.hits, now, 1)); n != min(1, len(tc.want)) {
				t.Errorf("limit 1 returned %d", n)
			}
		})
	}
}
