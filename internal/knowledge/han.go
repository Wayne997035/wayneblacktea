package knowledge

// Text search for Chinese. Neither backend's full-text search splits a run of
// Chinese into words, so a sentence only matched the same sentence. Here it is
// compared by pairs of neighbouring characters: each backend reports which
// pairs an item holds, and this file ranks the items for both.

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
)

const (
	// maxHanPairs bounds the pairs of one search. A longer text keeps those of
	// its start and its end, where a question usually is.
	maxHanPairs = 64
	// HanScanRunes is how much of each content is compared.
	HanScanRunes = 20000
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
			if r > unicode.MaxASCII && unicode.IsPunct(r) {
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
