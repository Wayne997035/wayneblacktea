package knowledge

// Text search for Chinese. Neither backend's full-text search splits a run of
// Chinese into words, so a sentence only matched the same sentence. Here it is
// compared by pairs of neighbouring characters, with package textmatch.

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/textmatch"
)

// SearchText is the text search of both backends: byPairs for the Chinese in
// query, fullText for the rest of it, merged by rank. A query without Chinese
// goes to fullText as written, and so does one with nothing but characters that
// carry no topic. [F1224-711] byPairs reads only the start of a long content, so
// for nothing but Chinese the items only fullText finds follow its own, which
// keep the order both backends share. [F1224-777] An item too long for byPairs to
// have read to its end may take the place of one that holds a part of query only.
// [F1224-793]
func SearchText(
	ctx context.Context, query string, limit int,
	byPairs func(ctx context.Context, pairs []string, limit int) ([]db.KnowledgeItem, error),
	fullText func(ctx context.Context, query string, limit int) ([]db.KnowledgeItem, error),
) ([]db.KnowledgeItem, error) {
	pairs, rest := textmatch.Split(query)
	if len(pairs) == 0 {
		return fullText(ctx, cmp.Or(rest, query), limit)
	}
	found, err := byPairs(ctx, pairs, limit)
	if err != nil {
		return nil, err
	}
	other, err := fullText(ctx, cmp.Or(rest, query), limit)
	if err != nil {
		return nil, err
	}
	if rest != "" {
		return mergeRRF(found, other, limit), nil
	}
	var long, short []db.KnowledgeItem
	for _, it := range other {
		switch {
		case slices.ContainsFunc(found, func(f db.KnowledgeItem) bool { return f.ID == it.ID }):
		case utf8.RuneCountInString(it.Content) > textmatch.ScanRunes:
			long = append(long, it)
		default:
			short = append(short, it)
		}
	}
	places := min(len(long), placesForLong(limit))
	for i := len(found) - 1; i >= 0 && len(found)+places > limit; i-- {
		if !holdsAll(found[i], query) {
			found = slices.Delete(found, i, i+1)
		}
	}
	found = append(append(found, long...), short...)
	return found[:min(len(found), limit)], nil
}

// placesForLong is how many of limit places long items may take from others: a
// fifth, but one at least, and never the only place. [F1224-793]
func placesForLong(limit int) int {
	if limit < 2 {
		return 0
	}
	return max(limit/5, 1)
}

// holdsAll reports whether it has every run of Chinese in query, also inside a
// sentence, where full-text search does not find it. [F1224-793]
func holdsAll(it db.KnowledgeItem, query string) bool {
	for _, run := range strings.FieldsFunc(query, func(r rune) bool { return !unicode.Is(unicode.Han, r) }) {
		if !strings.Contains(it.Title, run) && !strings.Contains(it.Content, run) {
			return false
		}
	}
	return true
}

// OrSharedWords returns found, or when a search found nothing at all the items
// that share the most of the words of query, best first: full-text search needs
// every word, and a question has words no note has. No embedding is involved.
// [F1224-738]
func OrSharedWords(
	ctx context.Context, query string, limit int, found []db.KnowledgeItem,
	byWords func(ctx context.Context, words []string, limit int) ([]db.KnowledgeItem, error),
) ([]db.KnowledgeItem, error) {
	if len(found) > 0 {
		return found, nil
	}
	words := textmatch.Words(query)
	if len(words) == 0 {
		return found, nil
	}
	return byWords(ctx, words, limit)
}
