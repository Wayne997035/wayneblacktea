package knowledge

// Text search for Chinese. Neither backend's full-text search splits a run of
// Chinese into words, so a sentence only matched the same sentence. Here it is
// compared by pairs of neighbouring characters, with package textmatch.

import (
	"cmp"
	"context"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/textmatch"
)

// SearchText is the text search of both backends: byPairs for the Chinese in
// query, fullText for the rest of it, merged by rank. A query without Chinese
// goes to fullText as written, and so does one with nothing but characters that
// carry no topic. [F1224-711]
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
	if rest == "" {
		return found, nil
	}
	other, err := fullText(ctx, rest, limit)
	if err != nil {
		return nil, err
	}
	return mergeRRF(found, other, limit), nil
}
