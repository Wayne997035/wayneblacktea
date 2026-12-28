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
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/decay"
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
	pairs = bothEnds(pairs)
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

// bothEnds keeps at most maxTerms terms, half from each end.
func bothEnds(terms []string) []string {
	if n := len(terms); n > maxTerms {
		return slices.Concat(terms[:maxTerms/2], terms[n-maxTerms/2:])
	}
	return terms
}

// stopWords carry no topic: the English stop words of Postgres of three letters
// or more, and words that make up a question without saying what it is about.
// [F1224-731]
var stopWords = strings.Fields(`
	myself our ours ourselves you your yours yourself yourselves him his himself she her hers herself its itself
	they them their theirs themselves what which who whom this that these those are was were been being have has
	had having does did doing the and but because until while for with about against between into through during
	before after above below from down out off over under again further then once here there when where why how all
	any both each few more most other some such nor not only own same than too very can will just don should now

	could would may might must shall let get got make made use used using want need know think tell show give see
	look help try work works working mean means like thing things way one every much many also please`)

// Words are the words of text that are not Chinese, in lower case, each once:
// three letters or digits or more, without the stop words. [F1224-731]
func Words(text string) []string {
	_, rest := Split(text)
	var words []string
	seen := map[string]bool{} // [F1224-786] a text may hold very many words
	for _, w := range strings.FieldsFunc(strings.ToLower(rest), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if utf8.RuneCountInString(w) >= 3 && !seen[w] && !slices.Contains(stopWords, w) {
			seen[w] = true
			words = append(words, w)
		}
	}
	return bothEnds(words)
}

// Terms are what a sentence is searched by where there is no full-text search:
// its pairs of Chinese characters and its Words. [F1224-731]
func Terms(text string) []string {
	pairs, _ := Split(text)
	return slices.Concat(pairs, Words(text))
}

// Hit is one item that holds at least one term.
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

// Source says where one kind of item is searched. All of it is SQL written in
// this module, never input. In Body and Where the parameters are those of the
// backend's query: 2 is ScanRunes, 4 and up are the source's own. [F1224-732]
type Source struct {
	Table string // read as t
	// Title and Body are what the terms are looked up in. The terms are in lower
	// case.
	Title, Body string
	// Strength names importance, base_lambda, recall_count and seen_at.
	Strength string
	Where    string
}

// NoStrength is the Strength of items that do not fade.
const NoStrength = "0.0 AS importance, 0.0 AS base_lambda, 0 AS recall_count, t.created_at AS seen_at"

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
