package knowledge

// Text search for Chinese. Neither backend's full-text search splits a run of
// Chinese into words, so a sentence only matched the same sentence. Here it is
// compared by pairs of neighbouring characters: each backend reports which
// pairs an item holds, and this file ranks the items for both.

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decay"
)

const (
	// maxHanPairs bounds the pairs of one search. A longer text keeps those of
	// its start and its end, where a question usually is.
	maxHanPairs = 64
	// HanScanRunes is how much of each content is compared.
	HanScanRunes = 20000

	// hanTitleWeight is above the most a pair in the content can count (1.69).
	hanTitleWeight = 2.0
	// hanMinCoverage is the least share of the best item's pairs, by rarity,
	// that an item must hold.
	hanMinCoverage = 0.5
	// The constants of BM25.
	hanK1 = 1.2
	hanB  = 0.75
)

// hanStop are characters that carry no topic. A pair never spans one.
const hanStop = "的了嗎呢吧啊喔們我你妳您他她它這那哪些麼什怎很於之是"

// splitHan splits a search text into the pairs of neighbouring Chinese
// characters, each once, and the rest, for full-text search. A text with no
// pair falls back to its single characters. Without any Chinese the rest is the
// text as written. [F1224-710]
func splitHan(query string) (pairs []string, rest string) {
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
		if strings.ContainsRune(hanStop, r) {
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
	if n := len(pairs); n > maxHanPairs {
		pairs = slices.Concat(pairs[:maxHanPairs/2], pairs[n-maxHanPairs/2:])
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

// SearchText is the text search of both backends: byPairs for the Chinese in
// query, fullText for the rest of it, merged by rank. A query without Chinese
// goes to fullText as written, and so does one with nothing but characters that
// carry no topic. [F1224-711]
func SearchText(
	ctx context.Context, query string, limit int,
	byPairs func(ctx context.Context, pairs []string, limit int) ([]db.KnowledgeItem, error),
	fullText func(ctx context.Context, query string, limit int) ([]db.KnowledgeItem, error),
) ([]db.KnowledgeItem, error) {
	pairs, rest := splitHan(query)
	if len(pairs) == 0 {
		return fullText(ctx, cmp.Or(rest, query), limit)
	}
	found, err := byPairs(ctx, pairs, limit)
	if err != nil {
		return nil, err
	}
	if rest == "" {
		return found, nil
	}
	other, err := fullText(ctx, rest, limit)
	if err != nil {
		return nil, err
	}
	return mergeRRF(found, other, limit), nil
}

// HanHit is one item that holds at least one pair.
type HanHit struct {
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

// RankHan returns the ids of the best hits, at most limit: rare pairs count
// more, a pair in the title more than one in the content, a pair in a short
// content more than one in a long content, and what was used lately comes first
// among equals. [F1224-712]
func RankHan(hits []HanHit, now time.Time, limit int) []uuid.UUID {
	held := make([][]int, len(hits))
	df := map[int]int{}
	for i, h := range hits {
		held[i] = slices.Compact(slices.Sorted(slices.Values(slices.Concat(h.Title, h.Body))))
		for _, p := range held[i] {
			df[p]++
		}
	}
	type scored struct {
		HanHit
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
			length = (hanK1 + 1) / (1 + hanK1*(1-hanB+hanB*float64(h.BodyRunes)/h.AvgRunes))
		}
		strength := decay.ComputeStrength(h.Importance, h.BaseLambda, now.Sub(h.SeenAt).Hours()/24, h.RecallCount)
		s := scored{HanHit: h, coverage: weigh(held[i])}
		// 1 + strength: an old item keeps the worth of its match
		s.score = (hanTitleWeight*weigh(h.Title) + length*weigh(h.Body)) * (1 + strength)
		best = max(best, s.coverage)
		out = append(out, s)
	}
	// by coverage, not score: a long content that holds the pairs stays
	out = slices.DeleteFunc(out, func(s scored) bool { return s.coverage < hanMinCoverage*best })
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
func InOrder(ids []uuid.UUID, items []db.KnowledgeItem) []db.KnowledgeItem {
	out := make([]db.KnowledgeItem, 0, len(items))
	for _, id := range ids {
		if i := slices.IndexFunc(items, func(it db.KnowledgeItem) bool { return it.ID == id }); i >= 0 {
			out = append(out, items[i])
		}
	}
	return out
}
