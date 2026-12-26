// Package textmatch finds the rows that share the most with a sentence, without
// a full-text index and the same way on both backends: a sentence is cut into
// terms, each backend reports which terms a row holds, and Rank orders the rows.
// [F1224-730]
package textmatch

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/decay"
)

const (
	// maxTerms bounds the pairs of one search. A longer text keeps those of
	// its start and its end, where a question usually is.
	maxTerms = 64
	// ScanRunes is how much of each content is compared.
	ScanRunes = 20000

	// titleWeight is above the most a pair in the content can count (1.69).
	titleWeight = 2.0
	// minCoverage is the least share of the best item's pairs, by rarity,
	// that an item must hold.
	minCoverage = 0.5
	// The constants of BM25.
	k1 = 1.2
	b  = 0.75
)

// stopRunes are characters that carry no topic. A pair never spans one.
const stopRunes = "的了嗎呢吧啊喔們我你妳您他她它這那哪些麼什怎很於之是"

// Split splits a search text into the pairs of neighbouring Chinese
// characters, each once, and the rest, for full-text search. A text with no
// pair falls back to its single characters. Without any Chinese the rest is the
// text as written. [F1224-710]
func Split(query string) (pairs []string, rest string) {
	isHan := func(r rune) bool { return unicode.Is(unicode.Han, r) }
	if !strings.ContainsFunc(query, isHan) {
		return nil, query
	}
	var singles []string
	var other strings.Builder
	var prev rune // 0 when the next character starts anew
	seen := map[string]bool{}
	add := func(list []string, s string) []string {
		if seen[s] {
			return list
		}
		seen[s] = true
		return append(list, s)
	}
	for _, r := range query {
		if !isHan(r) {
			prev = 0
			if r > unicode.MaxASCII && (unicode.IsPunct(r) || unicode.IsSymbol(r)) {
				r = ' '
			}
			other.WriteRune(r)
			continue
		}
		other.WriteByte(' ')
		if strings.ContainsRune(stopRunes, r) {
			prev = 0
			continue
		}
		singles = add(singles, string(r))
		if prev != 0 {
			pairs = add(pairs, string([]rune{prev, r}))
		}
		prev = r
	}
	if len(pairs) == 0 {
		pairs = singles
	}
	if n := len(pairs); n > maxTerms {
		pairs = slices.Concat(pairs[:maxTerms/2], pairs[n-maxTerms/2:])
	}
	// One letter or digit is no search term: SQLite would match every word that
	// starts with it.
	words := slices.DeleteFunc(strings.Fields(other.String()), func(w string) bool {
		n := 0
		for _, r := range w {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				n++
			}
		}
		return n < 2
	})
	return pairs, strings.Join(words, " ")
}

// Hit is one item that holds at least one pair.
type Hit struct {
	ID          uuid.UUID
	Title, Body []int // which pairs, by index
	BodyRunes   int
	Importance  float64
	BaseLambda  float64
	RecallCount int
	SeenAt      time.Time // last recall, else creation
	CreatedAt   time.Time
	Items       int     // how many items were compared
	AvgRunes    float64 // the mean of their BodyRunes
}

// Rank returns the ids of the best hits, at most limit: rare pairs count
// more, a pair in the title more than one in the content, a pair in a short
// content more than one in a long content, and what was used lately comes first
// among equals. [F1224-712]
func Rank(hits []Hit, now time.Time, limit int) []uuid.UUID {
	held := make([][]int, len(hits))
	df := map[int]int{}
	for i, h := range hits {
		held[i] = slices.Compact(slices.Sorted(slices.Values(slices.Concat(h.Title, h.Body))))
		for _, p := range held[i] {
			df[p]++
		}
	}
	type scored struct {
		Hit
		coverage, score float64
	}
	out := make([]scored, 0, len(hits))
	best := 0.0
	for i, h := range hits {
		weigh := func(pairs []int) (sum float64) {
			for _, p := range pairs {
				sum += math.Log(1 + float64(h.Items)/float64(df[p]))
			}
			return sum
		}
		length := 1.0
		if h.AvgRunes > 0 { // every content empty: 0/0
			length = (k1 + 1) / (1 + k1*(1-b+b*float64(h.BodyRunes)/h.AvgRunes))
		}
		strength := decay.ComputeStrength(h.Importance, h.BaseLambda, now.Sub(h.SeenAt).Hours()/24, h.RecallCount)
		s := scored{Hit: h, coverage: weigh(held[i])}
		// 1 + strength: an old item keeps the worth of its match
		s.score = (titleWeight*weigh(h.Title) + length*weigh(h.Body)) * (1 + strength)
		best = max(best, s.coverage)
		out = append(out, s)
	}
	// by coverage, not score: a long content that holds the pairs stays
	out = slices.DeleteFunc(out, func(s scored) bool { return s.coverage < minCoverage*best })
	slices.SortFunc(out, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.score, a.score), b.CreatedAt.Compare(a.CreatedAt),
			strings.Compare(a.ID.String(), b.ID.String()))
	})
	out = out[:min(limit, len(out))]
	ids := make([]uuid.UUID, 0, len(out))
	for _, s := range out {
		ids = append(ids, s.ID)
	}
	return ids
}

// InOrder returns items in the order of ids; an id without an item is left out.
func InOrder[T any](ids []uuid.UUID, items []T, id func(T) uuid.UUID) []T {
	out := make([]T, 0, len(items))
	for _, want := range ids {
		if i := slices.IndexFunc(items, func(it T) bool { return id(it) == want }); i >= 0 {
			out = append(out, items[i])
		}
	}
	return out
}
