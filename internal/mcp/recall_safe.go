package mcp

import (
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// The three types below are what recall's knowledge / decisions / atoms
// branches return. Each lists its fields explicitly (never an embedded raw
// struct) with the same json tags as the raw type, so a column added to
// db.KnowledgeItem / db.Decision / atom.Atom later does NOT flow into recall
// until someone adds it here on purpose (TestRecallSafeTypes_FieldSets pins
// the key sets).
//
// The builders are the only code in this package, besides the three branch
// functions' store calls, that reads the raw types for recall. Every free-text
// field goes through the shared wrapUntrusted* wrapper first; the few fields
// those wrappers do not touch (knowledge source, decision source, atom
// parent_table) are clipSafe'd by the builder itself.

// recallKnowledgeItem is db.KnowledgeItem minus the embedding column.
type recallKnowledgeItem struct {
	ID             uuid.UUID          `json:"id"`
	Type           string             `json:"type"`
	Title          string             `json:"title"`
	Content        string             `json:"content"`
	Url            pgtype.Text        `json:"url"`
	Tags           []string           `json:"tags"`
	CreatedAt      pgtype.Timestamptz `json:"created_at"`
	UpdatedAt      pgtype.Timestamptz `json:"updated_at"`
	Source         string             `json:"source"`
	LearningValue  pgtype.Int4        `json:"learning_value"`
	WorkspaceID    pgtype.UUID        `json:"workspace_id"`
	Importance     float64            `json:"importance"`
	RecallCount    int32              `json:"recall_count"`
	LastRecalledAt pgtype.Timestamptz `json:"last_recalled_at"`
	BaseLambda     float64            `json:"base_lambda"`
	ArchivedAt     pgtype.Timestamptz `json:"archived_at"`
	ParentID       pgtype.UUID        `json:"parent_id"`
	HeadingPath    pgtype.Text        `json:"heading_path"`
	HeadingLevel   pgtype.Int4        `json:"heading_level"`
	ProjectID      pgtype.UUID        `json:"project_id"`
	TaskID         pgtype.UUID        `json:"task_id"`
	DecisionID     pgtype.UUID        `json:"decision_id"`
}

// recallDecisionItem carries exactly the 12 keys db.Decision.MarshalJSON
// emits (db.decisionJSON): no embedding, embedding_*, actor_session_id or
// confirmed_by_human. TestRecallDecisionItem_KeysMatchDecisionMarshalJSON
// binds the two key sets together.
type recallDecisionItem struct {
	ID           uuid.UUID          `json:"id"`
	ProjectID    pgtype.UUID        `json:"project_id"`
	RepoName     pgtype.Text        `json:"repo_name"`
	Title        string             `json:"title"`
	Context      string             `json:"context"`
	Decision     string             `json:"decision"`
	Rationale    string             `json:"rationale"`
	Alternatives pgtype.Text        `json:"alternatives"`
	CreatedAt    pgtype.Timestamptz `json:"created_at"`
	WorkspaceID  pgtype.UUID        `json:"workspace_id"`
	TaskID       pgtype.UUID        `json:"task_id"`
	Source       string             `json:"source"`
}

// recallAtomItem mirrors atom.Atom (same tags, same omitempty).
type recallAtomItem struct {
	ID           uuid.UUID  `json:"id"`
	WorkspaceID  *uuid.UUID `json:"workspace_id,omitempty"`
	ParentTable  string     `json:"parent_table"`
	ParentID     uuid.UUID  `json:"parent_id"`
	Content      string     `json:"content"`
	Keywords     []string   `json:"keywords"`
	Tags         []string   `json:"tags"`
	CreatedAt    time.Time  `json:"created_at"`
	DigestStatus *string    `json:"digest_status,omitempty"`
}

// newRecallKnowledgeItems builds the safe knowledge rows. Never returns nil.
func newRecallKnowledgeItems(items []db.KnowledgeItem) []recallKnowledgeItem {
	out := make([]recallKnowledgeItem, 0, len(items))
	for i := range items {
		// [F1203-70] title/content/url/heading_path/tags go through the shared
		// wrapper; source is the builder's own clipSafe (mutation anchors
		// M70 and M70s are the two single lines below).
		w := wrapUntrustedKnowledgeItem(&items[i])
		out = append(out, recallKnowledgeItem{
			ID:             w.ID,
			Type:           w.Type,
			Title:          w.Title,
			Content:        w.Content,
			Url:            w.Url,
			Tags:           w.Tags,
			CreatedAt:      w.CreatedAt,
			UpdatedAt:      w.UpdatedAt,
			Source:         clipSafe(w.Source, knowledgeTitleMaxRunes),
			LearningValue:  w.LearningValue,
			WorkspaceID:    w.WorkspaceID,
			Importance:     w.Importance,
			RecallCount:    w.RecallCount,
			LastRecalledAt: w.LastRecalledAt,
			BaseLambda:     w.BaseLambda,
			ArchivedAt:     w.ArchivedAt,
			ParentID:       w.ParentID,
			HeadingPath:    w.HeadingPath,
			HeadingLevel:   w.HeadingLevel,
			ProjectID:      w.ProjectID,
			TaskID:         w.TaskID,
			DecisionID:     w.DecisionID,
		})
	}
	return out
}

// newRecallDecisionItem builds one safe decision row.
func newRecallDecisionItem(d *db.Decision) recallDecisionItem {
	// [F1203-71] free text goes through the shared wrapper; source is the
	// builder's own clipSafe (mutation anchors M71 and M71s below). Only the
	// 12 decisionJSON fields are copied.
	w := wrapUntrustedDecision(d)
	return recallDecisionItem{
		ID:           w.ID,
		ProjectID:    w.ProjectID,
		RepoName:     w.RepoName,
		Title:        w.Title,
		Context:      w.Context,
		Decision:     w.Decision,
		Rationale:    w.Rationale,
		Alternatives: w.Alternatives,
		CreatedAt:    w.CreatedAt,
		WorkspaceID:  w.WorkspaceID,
		TaskID:       w.TaskID,
		Source:       clipSafe(w.Source, decisionTitleMaxRunes),
	}
}

// newRecallAtomItems builds the safe atom rows. Never returns nil.
func newRecallAtomItems(atoms []atom.Atom) []recallAtomItem {
	out := make([]recallAtomItem, 0, len(atoms))
	for i := range atoms {
		// [F1203-72] content/keywords/tags go through the shared wrapper;
		// parent_table is the builder's own clipSafe (mutation anchors M72 and
		// M72s below).
		w := wrapUntrustedAtom(atoms[i])
		out = append(out, recallAtomItem{
			ID:           w.ID,
			WorkspaceID:  w.WorkspaceID,
			ParentTable:  clipSafe(w.ParentTable, atomKeywordMaxRunes),
			ParentID:     w.ParentID,
			Content:      w.Content,
			Keywords:     w.Keywords,
			Tags:         w.Tags,
			CreatedAt:    w.CreatedAt,
			DigestStatus: w.DigestStatus,
		})
	}
	return out
}
