package handler_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
)

// SQLite twins of the taskBackend cases (bodies live in
// proposal_handler_task_helpers_test.go).

// newSQLiteTaskBackend opens a fresh :memory: SQLite DB (migrations applied by
// wbtsqlite.Open) wired to the real sqlite accept adapter.
func newSQLiteTaskBackend(t *testing.T) taskBackend {
	t.Helper()
	be, _ := newSQLiteTaskBackendWithDB(t)
	return be
}

// newSQLiteTaskBackendWithDB is newSQLiteTaskBackend that also returns the open
// database, for a test that has to read a column the taskBackend closures do not
// expose (tasks.project_id).
func newSQLiteTaskBackendWithDB(t *testing.T) (taskBackend, *wbtsqlite.DB) {
	t.Helper()
	ctx := context.Background()
	sdb, err := wbtsqlite.Open(ctx, ":memory:", "")
	if err != nil {
		t.Fatalf("wbtsqlite.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := sdb.Close(); err != nil {
			t.Logf("close sqlite: %v", err)
		}
	})

	propStore := wbtsqlite.NewProposalStore(sdb)
	deps := wbtsqlite.AcceptDeps{
		Proposal: propStore,
		GTD:      wbtsqlite.NewGTDStore(sdb),
		Learning: wbtsqlite.NewLearningStore(sdb),
		Decision: wbtsqlite.NewDecisionStore(sdb),
	}
	newAdapter := func(id uuid.UUID) proposal.AcceptAdapter { return wbtsqlite.NewAcceptAdapter(id, deps) }
	return taskBackend{
		name:       "sqlite",
		newAdapter: newAdapter,
		newHandler: func(wrap func(proposal.AcceptAdapter) proposal.AcceptAdapter) *handler.ProposalHandler {
			return handler.NewProposalHandler(propStore).
				WithGoalProjectAccept(func(id uuid.UUID) proposal.AcceptAdapter {
					a := newAdapter(id)
					if wrap != nil {
						return wrap(a)
					}
					return a
				})
		},
		create: func(t *testing.T, typ proposal.Type, payload []byte) uuid.UUID {
			t.Helper()
			p, err := propStore.Create(ctx, proposal.CreateParams{Type: typ, Payload: payload})
			if err != nil {
				t.Fatalf("Create proposal: %v", err)
			}
			return p.ID
		},
		status: func(t *testing.T, id uuid.UUID) string {
			t.Helper()
			p, err := propStore.Get(ctx, id)
			if err != nil {
				t.Fatalf("Get proposal: %v", err)
			}
			return p.Status
		},
		taskCount: func(t *testing.T, title string) int {
			t.Helper()
			return scanOneInt(t, sdb.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE title = ?", title).Scan)
		},
		taskCountByDescription: func(t *testing.T, description string) int {
			t.Helper()
			return scanOneInt(t, sdb.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE description = ?", description).Scan)
		},
		taskID: func(t *testing.T, title string) string {
			t.Helper()
			return scanOneString(t, sdb.QueryRowContext(ctx, "SELECT id FROM tasks WHERE title = ?", title).Scan)
		},
		taskKind: func(t *testing.T, title string) string {
			t.Helper()
			return scanOneString(t, sdb.QueryRowContext(ctx, "SELECT kind FROM tasks WHERE title = ?", title).Scan)
		},
		trackTitle: func(*testing.T, string) {},
	}, sdb
}

func TestConfirmProposal_TypeTask_SQLite_MaterialisesTasksRow(t *testing.T) {
	runTaskMaterialises(t, newSQLiteTaskBackend(t))
}

func TestConfirmProposal_TypeTask_SQLite_MissingTitle_BadRequest(t *testing.T) {
	runTaskBadPayload(t, newSQLiteTaskBackend(t), func(description string) []byte {
		return mustMarshal(t, map[string]any{"description": description})
	}, taskMissingTitleText)
}

func TestConfirmProposal_TypeTask_SQLite_WarnMode_StillCreates(t *testing.T) {
	runTaskWarnMode(t, newSQLiteTaskBackend(t), taskWarnVague, taskKindGeneral, taskVagueWarnings)
}

func TestConfirmProposal_TypeTask_SQLite_InvalidKind_WarnMode(t *testing.T) {
	runTaskWarnMode(t, newSQLiteTaskBackend(t), cleanKindTestDescription, taskBogusKind, taskBogusKindWarning)
}

func TestConfirmProposal_TypeTask_SQLite_StrictMode_BadRequest(t *testing.T) {
	runTaskStrictMode(t, newSQLiteTaskBackend(t), taskWarnVague, taskKindGeneral, taskVagueWarnings)
}

func TestConfirmProposal_TypeTask_SQLite_InvalidKind_StrictMode(t *testing.T) {
	runTaskStrictMode(t, newSQLiteTaskBackend(t), cleanKindTestDescription, taskBogusKind, taskBogusKindWarning)
}

func TestConfirmProposal_TypeTask_SQLite_StrictMode_CleanStillCreates(t *testing.T) {
	runTaskStrictCleanStillCreates(t, newSQLiteTaskBackend(t))
}

func TestConfirmProposal_TypeTask_SQLite_ResolveFails_RollsBackTask(t *testing.T) {
	runTaskResolveFails(t, newSQLiteTaskBackend(t))
}

func TestConfirmProposal_TypeTask_SQLite_DoubleAccept_Conflict(t *testing.T) {
	runTaskDoubleAccept(t, newSQLiteTaskBackend(t))
}

func TestConfirmProposal_TypeTask_SQLite_PayloadRejected_BadRequest(t *testing.T) {
	runTaskPayloadRejected(t, newSQLiteTaskBackend(t))
}

func TestConfirmProposal_TypeTask_SQLite_CapBoundaries_Accepted(t *testing.T) {
	runTaskCapBoundaries(t, newSQLiteTaskBackend(t))
}

func TestConfirmBatch_TypeTask_SQLite_MaterialisesTasks(t *testing.T) {
	runBatchTaskMaterialises(t, newSQLiteTaskBackend(t))
}

func TestConfirmBatch_TypeTask_SQLite_MixedValidAndInvalid(t *testing.T) {
	runBatchTaskMixedValidAndInvalid(t, newSQLiteTaskBackend(t))
}

func TestConfirmBatch_TypeTask_SQLite_BatchInvalidKind_WarnMode(t *testing.T) {
	runBatchTaskInvalidKindWarnMode(t, newSQLiteTaskBackend(t))
}

func TestConfirmBatch_TypeTask_SQLite_BatchStrict_PerRow(t *testing.T) {
	runBatchTaskStrictPerRow(t, newSQLiteTaskBackend(t))
}

func TestConfirmBatch_TypeTask_SQLite_BatchReject_NoGate(t *testing.T) {
	runBatchTaskRejectNoGate(t, newSQLiteTaskBackend(t))
}

func TestConfirmBatch_TypeTask_SQLite_BatchAlreadyAccepted_Skipped(t *testing.T) {
	runBatchTaskAlreadyAccepted(t, newSQLiteTaskBackend(t))
}

func TestConfirmBatch_TypeTask_SQLite_BatchResolveFails_RollsBackTask(t *testing.T) {
	runBatchTaskResolveFails(t, newSQLiteTaskBackend(t))
}

// TestAcceptTaskProposal_SQLite_PayloadProjectIDIgnored pins today's behaviour of
// the task accept path: TaskPayload has no project field, so a project_id key in
// the payload is dropped, the accept succeeds, and the task row's project_id is
// exactly NULL. A future change that starts reading project_id from the payload
// without validating it makes this red. [F1203-65]
func TestAcceptTaskProposal_SQLite_PayloadProjectIDIgnored(t *testing.T) {
	be, sdb := newSQLiteTaskBackendWithDB(t)
	t.Setenv("WBT_STRICT_VAGUENESS", taskStrictOff)
	h := be.newHandler(nil)
	title := be.uniqueTitle(t, "payload-project")
	payload := mustMarshal(t, map[string]any{
		"title":       title,
		"description": cleanKindTestDescription,
		"kind":        taskKindGeneral,
		"project_id":  uuid.NewString(),
	})
	id := be.create(t, proposal.TypeTask, payload)

	rec := postConfirm(h, id, acceptBody)

	requireCount(t, "tasks rows", be.taskCount(t, title), 1)
	requireTaskProposalStatus(t, be, id, proposalAccepted)
	if rec.Code != 200 {
		t.Errorf("accept status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	var projectID sql.NullString
	row := sdb.QueryRowContext(context.Background(), "SELECT project_id FROM tasks WHERE title = ?", title)
	if err := row.Scan(&projectID); err != nil {
		t.Fatalf("read project_id: %v", err)
	}
	if projectID.Valid {
		t.Errorf("tasks.project_id = %q, want NULL (the payload's project_id must be ignored)", projectID.String)
	}
}
