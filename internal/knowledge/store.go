package knowledge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	pgvector "github.com/pgvector/pgvector-go"
)

// contextPackEmbedMaxPerWindow/contextPackEmbedWindow bound how many live
// embedding-API calls assemble_context (via SearchReadOnly) can drive per
// process-wide time window, so a looping/prompt-injected agent calling
// assemble_context in a tight loop cannot cause unbounded embedding spend
// (OWASP LLM04). Same 60/min value already used twice in this codebase for
// the identical concern: internal/mcp/middleware_decision_proposer.go
// (mcpDecisionProposerBudget) and internal/mcp/middleware_classify.go
// (mcpClassifyBudget, tryAcquireClassifyToken).
const (
	contextPackEmbedMaxPerWindow = 60
	contextPackEmbedWindow       = time.Minute
)

// contextPackEmbedBudget is a simple token-bucket rate limiter that refills
// the full quota at the start of each window — same shape as
// mcpClassifyBudget (internal/mcp/middleware_classify.go), deliberately not
// golang.org/x/time/rate for this exact problem class (see that file's
// comment for the rationale).
var contextPackEmbedBudget = struct {
	mu      sync.Mutex
	tokens  int
	resetAt time.Time
}{tokens: contextPackEmbedMaxPerWindow}

// tryAcquireContextPackEmbedToken returns true if budget remains in the
// current window. It refills the bucket when the window has elapsed.
// Concurrency-safe.
func tryAcquireContextPackEmbedToken(now time.Time) bool {
	contextPackEmbedBudget.mu.Lock()
	defer contextPackEmbedBudget.mu.Unlock()
	if now.After(contextPackEmbedBudget.resetAt) {
		contextPackEmbedBudget.tokens = contextPackEmbedMaxPerWindow
		contextPackEmbedBudget.resetAt = now.Add(contextPackEmbedWindow)
	}
	if contextPackEmbedBudget.tokens <= 0 {
		return false
	}
	contextPackEmbedBudget.tokens--
	return true
}

// Store handles all database operations for the Knowledge bounded context.
type Store struct {
	q           *db.Queries
	embed       ai.ContextEmbeddingProvider
	pool        *pgxpool.Pool
	workspaceID pgtype.UUID
}

// NewStore returns a Store backed by the given connection pool, scoped to the
// optional workspace. nil workspaceID = legacy unscoped mode.
// embed may be nil — embedding operations are skipped gracefully when absent.
func NewStore(pool *pgxpool.Pool, embed ai.ContextEmbeddingProvider, workspaceID *uuid.UUID) *Store {
	var ws pgtype.UUID
	if workspaceID != nil {
		ws = pgtype.UUID{Bytes: [16]byte(*workspaceID), Valid: true}
	}
	return &Store{
		q:           db.New(pool),
		embed:       embed,
		pool:        pool,
		workspaceID: ws,
	}
}

// WithoutEmbedding returns a copy of s that never calls the embedding provider,
// so its searches are full-text only. s is left as it was. [F1224-659]
func (s *Store) WithoutEmbedding() *Store {
	lexical := *s
	lexical.embed = nil
	return &lexical
}

// Embeds reports whether s has an embedding provider. [F1224-659]
func (s *Store) Embeds() bool { return s.embed != nil }

// selectCols is the explicit column list for all read queries.
// embedding is intentionally excluded: rows may have NULL embedding (async generation),
// and pgvector-go v0.3.0 DecodeBinary panics on empty bytes even with a pointer scan destination.
// Decay fields (importance, recall_count, last_recalled_at, base_lambda, archived_at) added in
// migration 000019. Hierarchy fields (parent_id, heading_path, heading_level) added in 000027.
// Cross-domain reference fields (project_id, task_id, decision_id) added in migration 000049.
const selectCols = `id, type, title, content, url, tags, created_at, updated_at, source, learning_value,
	importance, recall_count, last_recalled_at, base_lambda, archived_at,
	parent_id, heading_path, heading_level,
	project_id, task_id, decision_id`

// scanKnowledgeItem scans a row (21 columns, no embedding) into db.KnowledgeItem.
func scanKnowledgeItem(scan func(...any) error) (db.KnowledgeItem, error) {
	var i db.KnowledgeItem
	err := scan(
		&i.ID, &i.Type, &i.Title, &i.Content,
		&i.Url, &i.Tags,
		&i.CreatedAt, &i.UpdatedAt,
		&i.Source, &i.LearningValue,
		&i.Importance, &i.RecallCount, &i.LastRecalledAt, &i.BaseLambda, &i.ArchivedAt,
		&i.ParentID, &i.HeadingPath, &i.HeadingLevel,
		&i.ProjectID, &i.TaskID, &i.DecisionID,
	)
	return i, err
}

// dedupSimilarityThreshold is the cosine similarity threshold above which an incoming
// item is considered a duplicate of an existing one. 0.88 chosen for personal-use recall.
const dedupSimilarityThreshold = 0.88

// PreparedItem is the out-of-band result of AddItem's pre-write phase — URL
// exact-match dedup plus embedding generation + cosine-similarity dedup —
// computed by Prepare strictly before any transaction opens (ADR 0003's G1
// "先算後寫": docs/adr/0003-dual-backend-orchestration-seam-principle.md —
// the embedding call is external network I/O and must never run inside an
// open tx). WriteItemTx consumes a PreparedItem unchanged inside the tx that
// proposal.AcceptOrchestration's adapter opens via its BeginTx step
// (internal/proposal/accept_pg.go's pgAcceptAdapter).
type PreparedItem struct {
	// Params is the AddItemParams Prepare was called with, threaded through
	// so WriteItemTx does not require the caller to pass it a second time.
	Params AddItemParams
	// Vec is the computed embedding to store alongside the row, or nil when
	// no embedding was generated — either no embed client is configured or
	// the Embed call itself failed (both cases set DedupSkipped=true; see
	// embedAndCheckDupAtLevel's Warn log for which one happened).
	Vec []float32
	// DedupSkipped is true when the cosine-similarity dedup check did not
	// run at all (no embed client, Embed failed, or the similarity query
	// itself failed), as opposed to running and finding no duplicate at or
	// above dedupSimilarityThreshold. WriteItemTx does not branch on this
	// field; it exists so callers/tests can distinguish "no duplicate
	// found" from "dedup check never ran" without inspecting log output.
	DedupSkipped bool
}

// Prepare runs AddItem's out-of-band pre-write phase without writing
// anything: URL exact-match dedup (top-level items only, mirroring AddItem's
// existing p.ParentID == nil guard) then embedding generation +
// cosine-similarity dedup at p.HeadingLevel. Returns ErrDuplicate when either
// check finds a match. Extracted from AddItem so proposal.AcceptOrchestration
// (the ADR 0003 dual-backend orchestration seam) can run it strictly before
// opening the transaction WriteItemTx writes inside.
func (s *Store) Prepare(ctx context.Context, p AddItemParams) (PreparedItem, error) {
	// URL dedup only for top-level items.
	if p.ParentID == nil {
		if err := s.urlDedupCheck(ctx, p.URL); err != nil {
			return PreparedItem{}, err
		}
	}

	vec, skipped, err := s.embedAndCheckDupAtLevel(ctx, p.Title+" "+p.Content, p.HeadingLevel)
	if err != nil {
		return PreparedItem{}, err
	}
	return PreparedItem{Params: p, Vec: vec, DedupSkipped: skipped}, nil
}

// AddItem creates the knowledge item and synchronously generates and stores its embedding.
// If an embedding client is available:
//  1. URL exact-match check (fast, no Gemini call needed).
//  2. Vector cosine similarity check at the same heading_level (similarity >= 0.88 → ErrDuplicate).
//  3. INSERT, then immediately store the embedding.
//
// When p.Content contains ATX Markdown headings and p.ParentID is nil, a root row is
// inserted first, then each heading section is inserted as a child row (fan-out).
// Any Gemini error or nil vector (no API key) → dedup skipped, item inserted normally.
//
// Delegates steps 1-2 to Prepare and step 3 to writeItemRow (both extracted
// so proposal.AcceptOrchestration can reuse them split across its
// PrepareOutOfBand/tx-scoped Materialize steps — see Prepare's doc comment).
func (s *Store) AddItem(ctx context.Context, p AddItemParams) (*db.KnowledgeItem, error) {
	prep, err := s.Prepare(ctx, p)
	if err != nil {
		return nil, err
	}

	item, err := s.writeItemRow(ctx, s.pool, prep)
	if err != nil {
		return nil, err
	}

	// Fan-out: insert section children for top-level Markdown items.
	if p.ParentID == nil {
		if err := s.fanOutSections(ctx, item, p); err != nil {
			slog.Warn("knowledge fan-out failed", "root_id", item.ID, "err", err)
		}
	}

	return item, nil
}

// WriteItemTx inserts the row described by prep.Params inside the given open
// tx, writing the embedding computed by Prepare (prep.Vec) in the same tx
// when present. Companion to Prepare — see PreparedItem's doc comment for the
// split and ADR 0003 for why the two are separate calls. Used by
// internal/proposal/accept_pg.go's pgAcceptAdapter.Materialize (wired by the
// A1-seam task, not this one).
func (s *Store) WriteItemTx(ctx context.Context, tx pgx.Tx, prep PreparedItem) (*db.KnowledgeItem, error) {
	return s.writeItemRow(ctx, tx, prep)
}

// writeItemRow performs the INSERT ... RETURNING plus conditional embedding
// write shared by AddItem's non-tx path (dbtx = s.pool) and WriteItemTx's
// tx-scoped path (dbtx = the caller's pgx.Tx). db.DBTX is satisfied by both
// *pgxpool.Pool and pgx.Tx (identical Exec/Query/QueryRow signatures — see
// internal/db/db.go), so the same SQL text and scan logic serve both callers
// without duplicating either.
func (s *Store) writeItemRow(ctx context.Context, dbtx db.DBTX, prep PreparedItem) (*db.KnowledgeItem, error) {
	p := prep.Params
	var itemURL pgtype.Text
	if p.URL != "" {
		itemURL = pgtype.Text{String: p.URL, Valid: true}
	}
	tags := p.Tags
	if tags == nil {
		tags = []string{}
	}
	source := p.Source
	if source == "" {
		source = "manual"
	}
	var lv pgtype.Int4
	if p.LearningValue > 0 {
		lv = pgtype.Int4{Int32: int32(p.LearningValue), Valid: true} //nolint:gosec // G115: LearningValue is bounded 1-5 by caller
	}

	// Build hierarchy pgtype values.
	var parentID pgtype.UUID
	if p.ParentID != nil {
		parentID = pgtype.UUID{Bytes: *p.ParentID, Valid: true}
	}
	var headingPath pgtype.Text
	if p.HeadingPath != "" {
		headingPath = pgtype.Text{String: p.HeadingPath, Valid: true}
	}
	var headingLevel pgtype.Int4
	if p.HeadingLevel > 0 || p.ParentID != nil {
		headingLevel = pgtype.Int4{Int32: int32(p.HeadingLevel), Valid: true} //nolint:gosec // G115: HeadingLevel is ATX depth 0-6
	}

	var projectID pgtype.UUID
	if p.ProjectID != nil {
		projectID = pgtype.UUID{Bytes: *p.ProjectID, Valid: true}
	}
	var taskID pgtype.UUID
	if p.TaskID != nil {
		taskID = pgtype.UUID{Bytes: *p.TaskID, Valid: true}
	}
	var decisionID pgtype.UUID
	if p.DecisionID != nil {
		decisionID = pgtype.UUID{Bytes: *p.DecisionID, Valid: true}
	}

	const q = `INSERT INTO knowledge_items
		(type, title, content, url, tags, source, learning_value, workspace_id,
		 parent_id, heading_path, heading_level,
		 project_id, task_id, decision_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		RETURNING ` + selectCols

	item, err := scanKnowledgeItem(func(args ...any) error {
		return dbtx.QueryRow(
			ctx, q,
			p.Type, p.Title, p.Content, itemURL, tags, source, lv, s.workspaceID,
			parentID, headingPath, headingLevel,
			projectID, taskID, decisionID,
		).Scan(args...)
	})
	if err != nil {
		return nil, fmt.Errorf("creating knowledge item: %w", err)
	}

	if prep.Vec != nil {
		if err := s.writeEmbedding(ctx, dbtx, item.ID, prep.Vec); err != nil {
			return nil, err
		}
	}

	return &item, nil
}

// writeEmbedding stores vec against itemID via dbtx. Extracted out of
// writeItemRow so the tx-vs-pool error-handling branch below (added to fix
// the tx path silently swallowing embedding failures) doesn't push
// writeItemRow's cyclomatic complexity over the gocyclo threshold.
//
// Inside an open tx (WriteItemTx's path), a failed statement leaves Postgres
// in the aborted-transaction state (25P02): every subsequent statement in the
// same tx fails with the generic "current transaction is aborted" error, and
// the real cause (this embedding write failure) would otherwise only survive
// in the log. Propagate it so the caller can roll back with a diagnosable
// error instead of a dead end. AddItem's non-tx path (dbtx = s.pool) has no
// such blast radius — the row is already committed standalone — so it keeps
// the original warn-and-continue behavior.
func (s *Store) writeEmbedding(ctx context.Context, dbtx db.DBTX, itemID uuid.UUID, vec []float32) error {
	if err := db.New(dbtx).UpdateKnowledgeEmbedding(ctx, db.UpdateKnowledgeEmbeddingParams{
		ID:        itemID,
		Embedding: pgvector.NewVector(vec),
	}); err != nil {
		if _, isTx := dbtx.(pgx.Tx); isTx {
			return fmt.Errorf("storing embedding in tx: %w", err)
		}
		slog.Warn("storing embedding failed", "id", itemID, "err", err)
	}
	return nil
}

// fanOutSections parses Markdown headings from p.Content and inserts a child
// knowledge item per section, with parent_id = root.ID.
func (s *Store) fanOutSections(ctx context.Context, root *db.KnowledgeItem, p AddItemParams) error {
	sections := ParseMarkdownSections(p.Content)
	if len(sections) == 0 {
		return nil
	}
	parentBytes := [16]byte(root.ID)
	for _, sec := range sections {
		childP := AddItemParams{
			Type:         p.Type,
			Title:        sec.Title,
			Content:      sec.Content,
			Tags:         p.Tags,
			Source:       p.Source,
			ParentID:     &parentBytes,
			HeadingPath:  sec.HeadingPath,
			HeadingLevel: sec.Level,
		}
		if _, err := s.AddItem(ctx, childP); err != nil {
			// [F1213-60] The heading path is made of the item's own section
			// titles: log its length only, like every other title.
			slog.Warn("knowledge fan-out child insert failed",
				"root_id", root.ID, "heading_len", len(sec.HeadingPath), "err", err)
		}
	}
	return nil
}

// urlDedupCheck returns ErrDuplicate if an item with the same URL already
// exists in the current workspace scope.
func (s *Store) urlDedupCheck(ctx context.Context, url string) error {
	if url == "" {
		return nil
	}
	const q = `SELECT title FROM knowledge_items
		WHERE url = $1
		  AND ($2::uuid IS NULL OR workspace_id = $2)
		LIMIT 1`
	var existingTitle string
	err := s.pool.QueryRow(ctx, q, url, s.workspaceID).Scan(&existingTitle)
	if err == nil {
		return ErrDuplicate{ExistingTitle: existingTitle, Similarity: 1.0}
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("url dedup check: %w", err)
	}
	return nil
}

// embedAndCheckDupAtLevel computes the embedding for text and checks cosine
// similarity against existing items at the same heading_level. Dedup only
// compares same-level rows so section children do not falsely match root
// docs. skipped is true whenever the cosine-similarity check did not run to
// completion (no embed client, Embed failure, or similarity-query failure) —
// see PreparedItem.DedupSkipped's doc comment.
func (s *Store) embedAndCheckDupAtLevel(ctx context.Context, text string, level int) (vec []float32, skipped bool, err error) {
	if s.embed == nil {
		return nil, true, nil
	}
	embedCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	vec, err = s.embed.Embed(embedCtx, text)
	if err != nil {
		slog.Warn("embed failed during dedup, skipping similarity check", "err", err)
		return nil, true, nil
	}

	existingTitle, similarity, found, simErr := s.findSimilarAtLevel(ctx, vec, level)
	if simErr != nil {
		slog.Warn("similarity check failed, skipping dedup", "err", simErr)
		return vec, true, nil
	}
	if found && similarity >= dedupSimilarityThreshold {
		return nil, false, ErrDuplicate{ExistingTitle: existingTitle, Similarity: similarity}
	}
	return vec, false, nil
}

// findSimilarAtLevel returns the title and cosine similarity of the most similar
// stored item at the given heading_level within the current workspace scope.
// Returns found=false when no items have embeddings at that level yet.
// heading_level=0 matches rows where heading_level IS NULL or heading_level=0
// (backward compat with pre-000027 rows).
func (s *Store) findSimilarAtLevel(ctx context.Context, vec []float32, level int) (
	title string, similarity float64, found bool, err error,
) {
	const q = `SELECT title, 1 - (embedding <=> $1::vector) AS similarity
		FROM knowledge_items
		WHERE embedding IS NOT NULL
		  AND ($2::uuid IS NULL OR workspace_id = $2)
		  AND (COALESCE(heading_level, 0) = $3)
		ORDER BY embedding <=> $1::vector
		LIMIT 1`

	v := pgvector.NewVector(vec)
	//nolint:gosec // G115: level is ATX heading depth 0-6, not user-controlled
	err = s.pool.QueryRow(ctx, q, v, s.workspaceID, int32(level)).Scan(&title, &similarity)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false, nil // no items with embeddings at this level yet
	}
	if err != nil {
		return "", 0, false, fmt.Errorf("similarity query: %w", err)
	}
	return title, similarity, true, nil
}

// searchCore performs the FTS + optional vector-similarity fan-out shared by
// Search and SearchReadOnly: full-text search, then (if an embedding client
// is available and the query has more than 3 words) a vector similarity pass
// merged in via Reciprocal Rank Fusion. Results are ordered by strength ×
// similarity DESC (Ebbinghaus decay weighting). It performs no writes; it
// returns the merged result plus the raw FTS/vector hit sets so the caller
// decides whether to bump recall. throttleEmbed gates the live embedding
// call against contextPackEmbedBudget — only SearchReadOnly's assemble_context
// path sets this true; Search (search_knowledge, recall-bumping) stays
// unthrottled.
func (s *Store) searchCore(
	ctx context.Context, query string, limit int, throttleEmbed bool,
) (merged, ftsItems, vecItems []db.KnowledgeItem, err error) {
	// strength formula inline: importance * exp(-base_lambda*(1-importance*0.8)*age_days) * (1+recall_count*0.2)
	// ts_rank is the similarity signal for FTS. Combined: ORDER BY strength * ts_rank DESC.
	// Subquery wrapper required: Postgres does not allow ORDER BY to reference SELECT-list
	// aliases (strength, sim) in the same query level — wrapping materialises them first.
	const ftsQ = `SELECT ` + selectCols + `, strength, sim FROM (
		SELECT ` + selectCols + `,
			GREATEST(0.0, LEAST(1.0,
				importance
				* EXP(-base_lambda * (1.0 - importance * 0.8)
					* EXTRACT(EPOCH FROM (NOW() - COALESCE(last_recalled_at, created_at))) / 86400.0)
				* (1.0 + recall_count * 0.2)
			)) AS strength,
			ts_rank(to_tsvector('english', title || ' ' || content), plainto_tsquery('english', $1)) AS sim
		FROM knowledge_items
		WHERE to_tsvector('english', title || ' ' || content) @@ plainto_tsquery('english', $1)
		  AND archived_at IS NULL
		  AND ($3::uuid IS NULL OR workspace_id = $3)
	) sub
	ORDER BY strength * sim DESC
	LIMIT $2`

	rows, err := s.pool.Query(ctx, ftsQ, query, int32(limit), s.workspaceID) //nolint:gosec // G115: caller guarantees positive int32
	if err != nil {
		return nil, nil, nil, fmt.Errorf("FTS search: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		item, err := scanKnowledgeItemWithScore(rows.Scan)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("scanning FTS result: %w", err)
		}
		ftsItems = append(ftsItems, item)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, fmt.Errorf("iterating FTS results: %w", err)
	}

	// Vector search: only if embedding client has an API key and query is > 3 words.
	words := strings.Fields(query)
	if s.embed == nil || len(words) <= 3 {
		return ftsItems, ftsItems, nil, nil
	}

	if throttleEmbed && !tryAcquireContextPackEmbedToken(time.Now()) { // [F0929-74]
		slog.Debug("searchCore: embed budget exhausted this window, returning FTS-only", "window", contextPackEmbedWindow)
		return ftsItems, ftsItems, nil, nil
	}

	vec, err := s.embed.Embed(ctx, query)
	if err != nil {
		slog.Warn("vector search embedding failed, returning FTS results only", "err", err)
		return ftsItems, ftsItems, nil, nil
	}
	if vec == nil {
		return ftsItems, ftsItems, nil, nil // no API key
	}

	vecItems, err = s.vectorSearch(ctx, vec, limit)
	if err != nil {
		slog.Warn("vector search failed, returning FTS results only", "err", err)
		return ftsItems, ftsItems, nil, nil
	}

	merged = mergeRRF(ftsItems, vecItems, limit)
	return merged, ftsItems, vecItems, nil
}

// Search performs full-text search. If an embedding client is available and the query
// has more than 3 words, it also performs vector similarity search and merges results
// using Reciprocal Rank Fusion. Results are ordered by strength × similarity DESC
// (Ebbinghaus decay weighting). On each hit, recall_count is incremented and
// last_recalled_at is set atomically.
func (s *Store) Search(ctx context.Context, query string, limit int) ([]db.KnowledgeItem, error) {
	merged, ftsItems, vecItems, err := s.searchCore(ctx, query, limit, false)
	if err != nil {
		return nil, err
	}
	// Bump recall atomically for returned items.
	s.bumpRecall(ctx, ftsItems)
	// Bump recall for any items returned only from vector search.
	if len(vecItems) > 0 {
		s.bumpRecall(ctx, vecItems)
	}
	return merged, nil
}

// SearchReadOnly performs the identical FTS+vector search as Search but never
// mutates knowledge_items — no recall_count/last_recalled_at bump. Used by
// contextpack.Assembler.retrieveKnowledge so assemble_context stays genuinely
// read-only (internal/discipline/discipline.go DeliberatelyExcludedTools).
func (s *Store) SearchReadOnly(ctx context.Context, query string, limit int) ([]db.KnowledgeItem, error) {
	merged, _, _, err := s.searchCore(ctx, query, limit, true)
	if err != nil {
		return nil, err
	}
	return merged, nil
}

// SearchCoarse searches only root rows (COALESCE(heading_level, 0) = 0 and
// parent_id IS NULL) for a coarse-grained overview search. Used by the
// search_knowledge MCP tool when mode="coarse".
func (s *Store) SearchCoarse(ctx context.Context, query string, limit int) ([]db.KnowledgeItem, error) {
	// Subquery wrapper required: Postgres does not allow ORDER BY to reference SELECT-list
	// aliases (strength, sim) in the same query level — wrapping materialises them first.
	const ftsQ = `SELECT ` + selectCols + `, strength, sim FROM (
		SELECT ` + selectCols + `,
			GREATEST(0.0, LEAST(1.0,
				importance
				* EXP(-base_lambda * (1.0 - importance * 0.8)
					* EXTRACT(EPOCH FROM (NOW() - COALESCE(last_recalled_at, created_at))) / 86400.0)
				* (1.0 + recall_count * 0.2)
			)) AS strength,
			ts_rank(to_tsvector('english', title || ' ' || content), plainto_tsquery('english', $1)) AS sim
		FROM knowledge_items
		WHERE to_tsvector('english', title || ' ' || content) @@ plainto_tsquery('english', $1)
		  AND archived_at IS NULL
		  AND parent_id IS NULL
		  AND COALESCE(heading_level, 0) = 0
		  AND ($3::uuid IS NULL OR workspace_id = $3)
	) sub
	ORDER BY strength * sim DESC
	LIMIT $2`

	rows, err := s.pool.Query(ctx, ftsQ, query, int32(limit), s.workspaceID) //nolint:gosec // G115: caller guarantees positive int32
	if err != nil {
		return nil, fmt.Errorf("coarse FTS search: %w", err)
	}
	defer rows.Close()

	var items []db.KnowledgeItem
	for rows.Next() {
		item, err := scanKnowledgeItemWithScore(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scanning coarse FTS result: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating coarse FTS results: %w", err)
	}
	s.bumpRecall(ctx, items)
	return items, nil
}

// vectorSearch executes a raw vector similarity query (only rows with non-null
// embeddings within the current workspace scope). Results are ordered by
// strength × cosine_similarity DESC so fresh high-importance items rank higher.
func (s *Store) vectorSearch(ctx context.Context, vec []float32, limit int) ([]db.KnowledgeItem, error) {
	v := pgvector.NewVector(vec)
	// cosine similarity = 1 - distance; strength multiplied for combined ranking.
	// Subquery wrapper required: Postgres does not allow ORDER BY to reference SELECT-list
	// aliases (strength, sim) in the same query level — wrapping materialises them first.
	const q = `SELECT ` + selectCols + `, strength, sim FROM (
		SELECT ` + selectCols + `,
			GREATEST(0.0, LEAST(1.0,
				importance
				* EXP(-base_lambda * (1.0 - importance * 0.8)
					* EXTRACT(EPOCH FROM (NOW() - COALESCE(last_recalled_at, created_at))) / 86400.0)
				* (1.0 + recall_count * 0.2)
			)) AS strength,
			(1.0 - (embedding <=> $1::vector)) AS sim
		FROM knowledge_items
		WHERE embedding IS NOT NULL
		  AND archived_at IS NULL
		  AND ($3::uuid IS NULL OR workspace_id = $3)
	) sub
	ORDER BY strength * sim DESC
	LIMIT $2`

	rows, err := s.pool.Query(ctx, q, v, limit, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("vector search query: %w", err)
	}
	defer rows.Close()

	var items []db.KnowledgeItem
	for rows.Next() {
		item, err := scanKnowledgeItemWithScore(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scanning vector search result: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating vector search results: %w", err)
	}
	return items, nil
}

// scanKnowledgeItemWithScore scans a row that includes two trailing score
// columns (strength FLOAT, sim FLOAT) appended by the strength-ranked query.
// The score columns are consumed but not stored in the model (used only for ORDER BY).
func scanKnowledgeItemWithScore(scan func(...any) error) (db.KnowledgeItem, error) {
	var (
		i             db.KnowledgeItem
		strength, sim float64
	)
	err := scan(
		&i.ID, &i.Type, &i.Title, &i.Content,
		&i.Url, &i.Tags,
		&i.CreatedAt, &i.UpdatedAt,
		&i.Source, &i.LearningValue,
		&i.Importance, &i.RecallCount, &i.LastRecalledAt, &i.BaseLambda, &i.ArchivedAt,
		&i.ParentID, &i.HeadingPath, &i.HeadingLevel,
		&i.ProjectID, &i.TaskID, &i.DecisionID,
		&strength, &sim,
	)
	return i, err
}

// bumpRecall increments recall_count and sets last_recalled_at=NOW() for all
// returned items using a single batched UPDATE. Each update is atomic via SQL;
// this prevents race conditions between concurrent searches on the same row.
// Errors are logged at warn level only — recall tracking is best-effort.
func (s *Store) bumpRecall(ctx context.Context, items []db.KnowledgeItem) {
	if len(items) == 0 {
		return
	}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID.String())
	}
	// Use ANY($1::uuid[]) for an atomic single-statement UPDATE.
	const q = `UPDATE knowledge_items
		SET recall_count = recall_count + 1,
		    last_recalled_at = NOW()
		WHERE id = ANY($1::uuid[])
		  AND ($2::uuid IS NULL OR workspace_id = $2)`
	if _, err := s.pool.Exec(ctx, q, ids, s.workspaceID); err != nil {
		slog.Warn("knowledge: bump recall failed", "count", len(items), "err", err)
	}
}

// SoftPruneDecayed implements decay.PrunerStore. It sets archived_at=NOW() on
// knowledge_items that are:
//   - not already archived (archived_at IS NULL)
//   - older than cutoff (created_at < cutoff, i.e. age > 90 days)
//   - Ebbinghaus strength < strengthThreshold
//
// Decisions table is never touched by this method.
func (s *Store) SoftPruneDecayed(ctx context.Context, cutoff time.Time, strengthThreshold float64) (int64, error) {
	const q = `UPDATE knowledge_items
		SET archived_at = NOW()
		WHERE archived_at IS NULL
		  AND created_at < $1
		  AND GREATEST(0.0, LEAST(1.0,
			importance
			* EXP(-base_lambda * (1.0 - importance * 0.8)
				* EXTRACT(EPOCH FROM (NOW() - COALESCE(last_recalled_at, created_at))) / 86400.0)
			* (1.0 + recall_count * 0.2)
		  )) < $2
		  AND ($3::uuid IS NULL OR workspace_id = $3)`
	tag, err := s.pool.Exec(ctx, q, cutoff, strengthThreshold, s.workspaceID)
	if err != nil {
		return 0, fmt.Errorf("soft prune knowledge_items: %w", err)
	}
	return tag.RowsAffected(), nil
}

// mergeRRF merges two ranked lists using Reciprocal Rank Fusion (k=60).
func mergeRRF(fts, vec []db.KnowledgeItem, limit int) []db.KnowledgeItem {
	const k = 60.0
	scores := make(map[uuid.UUID]float64)
	order := make([]uuid.UUID, 0)
	seen := make(map[uuid.UUID]bool)
	byID := make(map[uuid.UUID]db.KnowledgeItem)

	for rank, item := range fts {
		scores[item.ID] += 1.0 / (k + float64(rank+1))
		if !seen[item.ID] {
			order = append(order, item.ID)
			seen[item.ID] = true
		}
		byID[item.ID] = item
	}
	for rank, item := range vec {
		scores[item.ID] += 1.0 / (k + float64(rank+1))
		if !seen[item.ID] {
			order = append(order, item.ID)
			seen[item.ID] = true
		}
		byID[item.ID] = item
	}

	for i := 0; i < len(order)-1; i++ {
		for j := i + 1; j < len(order); j++ {
			if scores[order[j]] > scores[order[i]] {
				order[i], order[j] = order[j], order[i]
			}
		}
	}

	result := make([]db.KnowledgeItem, 0, limit)
	for _, id := range order {
		if len(result) >= limit {
			break
		}
		result = append(result, byID[id])
	}
	return result
}

// List returns knowledge items ordered by creation date.
func (s *Store) List(ctx context.Context, limit, offset int) ([]db.KnowledgeItem, error) {
	const q = `SELECT ` + selectCols + `
		FROM knowledge_items
		WHERE ($3::uuid IS NULL OR workspace_id = $3)
		ORDER BY created_at DESC
		LIMIT $1 OFFSET $2`

	rows, err := s.pool.Query(ctx, q, int32(limit), int32(offset), s.workspaceID) //nolint:gosec // G115: fits int32 by caller contract
	if err != nil {
		return nil, fmt.Errorf("listing knowledge items: %w", err)
	}
	defer rows.Close()

	var items []db.KnowledgeItem
	for rows.Next() {
		item, err := scanKnowledgeItem(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scanning knowledge item: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating knowledge items: %w", err)
	}
	if items == nil {
		return []db.KnowledgeItem{}, nil
	}
	return items, nil
}

// ListByProjectID returns knowledge items associated with a given project ID.
// Results are ordered by created_at DESC and capped at limit rows.
// SECURITY: scoped to workspace_id.
//
//nolint:dupl // intentionally mirrors ListByTaskID; WHERE column differs (project_id vs task_id); extraction adds no value
func (s *Store) ListByProjectID(ctx context.Context, projectID uuid.UUID, limit int) ([]db.KnowledgeItem, error) {
	const q = `SELECT ` + selectCols + `
		FROM knowledge_items
		WHERE project_id = $1
		  AND ($2::uuid IS NULL OR workspace_id = $2)
		ORDER BY created_at DESC
		LIMIT $3`
	rows, err := s.pool.Query(ctx, q, projectID, s.workspaceID, int32(limit)) //nolint:gosec // G115: limit positive by caller
	if err != nil {
		return nil, fmt.Errorf("listing knowledge by project_id %s: %w", projectID, err)
	}
	defer rows.Close()
	var items []db.KnowledgeItem
	for rows.Next() {
		item, err := scanKnowledgeItem(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scanning knowledge item for project: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating knowledge items for project: %w", err)
	}
	if items == nil {
		return []db.KnowledgeItem{}, nil
	}
	return items, nil
}

// ListByTaskID returns knowledge items associated with a given task ID.
// Results are ordered by created_at DESC and capped at limit rows.
// SECURITY: scoped to workspace_id.
//
//nolint:dupl // intentionally mirrors ListByProjectID; WHERE column differs (task_id vs project_id); extraction adds no value
func (s *Store) ListByTaskID(ctx context.Context, taskID uuid.UUID, limit int) ([]db.KnowledgeItem, error) {
	const q = `SELECT ` + selectCols + `
		FROM knowledge_items
		WHERE task_id = $1
		  AND ($2::uuid IS NULL OR workspace_id = $2)
		ORDER BY created_at DESC
		LIMIT $3`
	rows, err := s.pool.Query(ctx, q, taskID, s.workspaceID, int32(limit)) //nolint:gosec // G115: limit positive by caller
	if err != nil {
		return nil, fmt.Errorf("listing knowledge by task_id %s: %w", taskID, err)
	}
	defer rows.Close()
	var items []db.KnowledgeItem
	for rows.Next() {
		item, err := scanKnowledgeItem(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scanning knowledge item for task: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating knowledge items for task: %w", err)
	}
	if items == nil {
		return []db.KnowledgeItem{}, nil
	}
	return items, nil
}

// SearchByCosine returns the top-limit knowledge items whose embeddings are most
// similar to queryEmbedding, filtered by workspace_id.  Delegates to the
// existing vectorSearch method.
//
// SECURITY: filtered by workspace_id via vectorSearch → no cross-workspace data.
func (s *Store) SearchByCosine(ctx context.Context, queryEmbedding []float32, limit int) ([]db.KnowledgeItem, error) {
	if len(queryEmbedding) == 0 || limit <= 0 {
		return nil, nil
	}
	return s.vectorSearch(ctx, queryEmbedding, limit)
}

// UpdateLearningValue sets the star-rating (1–5) for the given knowledge item.
// Returns ErrNotFound when no row matches within the workspace scope.
func (s *Store) UpdateLearningValue(ctx context.Context, id uuid.UUID, value int) error {
	const q = `UPDATE knowledge_items
		SET learning_value = $1, updated_at = NOW()
		WHERE id = $2
		  AND ($3::uuid IS NULL OR workspace_id = $3)`
	tag, err := s.pool.Exec(ctx, q, int32(value), id, s.workspaceID) //nolint:gosec // G115: value validated 1–5 by handler
	if err != nil {
		return fmt.Errorf("updating learning_value for %s: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// GetByID returns a single knowledge item by ID within the current workspace
// scope. Returns ErrNotFound when the item does not exist or belongs to a
// different workspace.
func (s *Store) GetByID(ctx context.Context, id uuid.UUID) (*db.KnowledgeItem, error) {
	const q = `SELECT ` + selectCols + `
		FROM knowledge_items
		WHERE id = $1
		  AND ($2::uuid IS NULL OR workspace_id = $2)`
	item, err := scanKnowledgeItem(func(args ...any) error {
		return s.pool.QueryRow(ctx, q, id, s.workspaceID).Scan(args...)
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("getting knowledge item %s: %w", id, err)
	}
	return &item, nil
}

// ListChildren returns direct child rows of parentID, ordered by heading_level
// then created_at. Used by navigate_knowledge and outline_knowledge MCP tools.
func (s *Store) ListChildren(ctx context.Context, parentID uuid.UUID) ([]*db.KnowledgeItem, error) {
	const q = `SELECT ` + selectCols + `
		FROM knowledge_items
		WHERE parent_id = $1
		  AND ($2::uuid IS NULL OR workspace_id = $2)
		ORDER BY COALESCE(heading_level, 0) ASC, created_at ASC`

	rows, err := s.pool.Query(ctx, q, parentID, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("listing children of %s: %w", parentID, err)
	}
	defer rows.Close()

	var items []*db.KnowledgeItem
	for rows.Next() {
		item, err := scanKnowledgeItem(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scanning child item: %w", err)
		}
		cp := item
		items = append(items, &cp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating child items: %w", err)
	}
	if items == nil {
		return []*db.KnowledgeItem{}, nil
	}
	return items, nil
}

// ListRoots returns top-level knowledge items (parent_id IS NULL) within the
// workspace scope, ordered by creation date descending. Used by
// navigate_knowledge when no parent_id is supplied.
func (s *Store) ListRoots(ctx context.Context) ([]*db.KnowledgeItem, error) {
	const q = `SELECT ` + selectCols + `
		FROM knowledge_items
		WHERE parent_id IS NULL
		  AND ($1::uuid IS NULL OR workspace_id = $1)
		ORDER BY created_at DESC`

	rows, err := s.pool.Query(ctx, q, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("listing root knowledge items: %w", err)
	}
	defer rows.Close()

	var items []*db.KnowledgeItem
	for rows.Next() {
		item, err := scanKnowledgeItem(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scanning root item: %w", err)
		}
		cp := item
		items = append(items, &cp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating root items: %w", err)
	}
	if items == nil {
		return []*db.KnowledgeItem{}, nil
	}
	return items, nil
}
