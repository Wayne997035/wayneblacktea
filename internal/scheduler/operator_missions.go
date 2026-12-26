package scheduler

// The operator missions: each runs one of the existing proposal jobs unchanged
// with dependencies that meter the model, skip inputs handled before, stop when
// the run may not go on, and report what failed. [F1224-602]

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/aicost"
	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v2/internal/operator"
	"github.com/Wayne997035/wayneblacktea/v2/internal/playbook"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/Wayne997035/wayneblacktea/v2/internal/risk"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/google/uuid"
)

// OperatorMissionDeps is what the operator missions read, call and write.
type OperatorMissionDeps struct {
	GTD       gtd.StoreIface
	Decision  decision.StoreIface
	Knowledge knowledge.StoreIface
	Playbook  playbook.StoreIface
	Proposal  proposal.StoreIface
	Runs      wbtruntime.StoreIface  // nil: runs are not recorded
	Actions   capability.ActionStore // nil: proposals are not audited

	// NewReflector builds the model client of one run; what each call used goes
	// to rec. nil means there is no model key, and then there are no missions.
	NewReflector func(rec aicost.Recorder) ai.ReflectorIface
	// Ledger also gets every usage record, so the 30-day total keeps counting.
	Ledger      aicost.Recorder
	WorkspaceID *uuid.UUID
}

const (
	// modelProvider is the provider of every call: ai.Reflector is Claude only.
	modelProvider = "claude"
	// missionWriteTimeout bounds a write that was already allowed, so that it
	// either happens or does not even when the run is ending.
	missionWriteTimeout = 5 * time.Second

	actionProposeKnowledge = "propose_knowledge"
	actionProposePlaybook  = "propose_playbook"
)

// NewOperatorMissions returns the mission of every operator by key, or nil
// without NewReflector. [F1224-602]
func NewOperatorMissions(d OperatorMissionDeps) map[string]operator.Mission {
	if d.NewReflector == nil {
		return nil
	}
	return map[string]operator.Mission{
		operator.KeyActivityReview: d.mission(actionProposeKnowledge, func(r *missionRun) {
			runReflection(reflectionDeps{
				gtd:       missionGTD{StoreIface: d.GTD, r: r},
				decision:  missionDecisions{StoreIface: d.Decision, r: r},
				proposal:  missionProposals{StoreIface: d.Proposal, r: r},
				reflector: r.reflector(),
			})
		}),
		operator.KeyActivityDigest: d.mission(actionProposeKnowledge, func(r *missionRun) {
			runConsolidation(consolidationDeps{
				gtd:       missionGTD{StoreIface: d.GTD, r: r},
				proposal:  missionProposals{StoreIface: d.Proposal, r: r},
				reflector: r.reflector(),
			})
		}),
		operator.KeyKnowledgeDigest: d.mission(actionProposeKnowledge, func(r *missionRun) {
			runKnowledgeConsolidation(knowledgeConsolidationDeps{
				knowledge: missionKnowledge{StoreIface: d.Knowledge, r: r},
				proposal:  missionProposals{StoreIface: d.Proposal, r: r},
				reflector: r.reflector(),
			})
		}),
		operator.KeyPlaybookReview: d.mission(actionProposePlaybook, func(r *missionRun) {
			runPlaybookPromoter(playbookDeps{
				decision:  missionDecisions{StoreIface: d.Decision, r: r},
				playbook:  d.Playbook,
				proposal:  missionProposals{StoreIface: d.Proposal, r: r},
				reflector: r.reflector(),
			})
		}),
	}
}

// mission runs job with a fresh missionRun and reports how it went.
func (d OperatorMissionDeps) mission(action string, job func(*missionRun)) operator.Mission {
	return func(ctx context.Context, rc operator.RunContext) operator.Result {
		r := &missionRun{deps: d, ctx: ctx, rc: rc, action: action, handled: map[string]bool{}}
		started := time.Now()
		job(r)
		r.settle()
		if r.deferred > 0 {
			slog.Info("operator: groups left for the next run", "key", rc.Key, "groups", r.deferred)
		}
		res := r.result()
		res.Recorded = r.record(res, started)
		return res
	}
}

// missionInput is the model call whose proposals are being written.
type missionInput struct {
	digest            string
	attempted, stored int
}

// missionRun is what the wrappers of one run share. The job calls them one at a
// time, so it needs no lock.
type missionRun struct {
	deps   OperatorMissionDeps
	ctx    context.Context // the mission's: the jobs start their own from Background
	rc     operator.RunContext
	action string

	calls        []wbtruntime.RecordedCall
	capabilities []wbtruntime.CapabilityRecord
	current      *missionInput
	handled      map[string]bool
	digests      []string
	preview      []operator.PreviewItem
	proposals    int
	skipped      int
	deferred     int
	stopErr      error  // why no further call or write may happen
	failure      string // code of the first thing that failed
}

func (r *missionRun) fail(code string) {
	if r.failure == "" {
		r.failure = code
	}
}

func (r *missionRun) stop(err error) {
	if r.stopErr == nil {
		r.stopErr = err
	}
}

func (r *missionRun) markHandled(digest string) {
	if !r.handled[digest] {
		r.handled[digest] = true
		r.digests = append(r.digests, digest)
	}
}

// settle decides whether the latest input counts as handled: it does unless it
// had something to write and none of it was stored. [F1224-600]
func (r *missionRun) settle() {
	if in := r.current; in != nil && (in.attempted == 0 || in.stored > 0) {
		r.markHandled(in.digest)
	}
	r.current = nil
}

// result reports the run; the first matching rule wins. [F1224-601]
func (r *missionRun) result() operator.Result {
	res := operator.Result{Proposals: r.proposals, Digests: r.digests, Preview: r.preview}
	outcome, code, stopped := operator.StopReason(r.ctx, r.stopErr)
	switch {
	case stopped:
		res.Outcome, res.ErrorCode = outcome, code
	case r.failure != "":
		res.Outcome, res.ErrorCode = operator.OutcomeFailed, r.failure
	case len(r.calls) == 0 && r.skipped > 0:
		res.Outcome = operator.OutcomeNoNewInput
	case len(r.calls) == 0:
		res.Outcome = operator.OutcomeNothingToDo
	default:
		res.Outcome = operator.OutcomeSucceeded
	}
	return res
}

// record writes the runtime_runs row of a run that asked the model. [F1224-598]
func (r *missionRun) record(res operator.Result, started time.Time) bool {
	if len(r.calls) == 0 || r.deps.Runs == nil {
		return false
	}
	status, reason := wbtruntime.StatusCompleted, wbtruntime.FinishReason("stop")
	switch res.Outcome {
	case operator.OutcomeFailed:
		status, reason = wbtruntime.StatusFailed, wbtruntime.FinishReason(res.ErrorCode)
	case operator.OutcomeCancelled, operator.OutcomeInterrupted:
		status, reason = wbtruntime.StatusCancelled, wbtruntime.FinishReasonCancelled
	default:
	}
	finished, operatorID := time.Now(), r.rc.OperatorID
	run := wbtruntime.Run{
		ID:          r.rc.RunID,
		WorkspaceID: r.deps.WorkspaceID,
		Trigger:     wbtruntime.Trigger{Type: "operator", Ref: r.rc.Key + ":" + string(r.rc.Trigger)},
		Principal:   wbtruntime.Principal{Kind: policy.KindOperator, ID: r.rc.Key},
		OperatorID:  &operatorID,
		Status:      status,
		Budget: wbtruntime.Budget{
			MaxTurns:        operator.MaxCalls,
			MaxDuration:     operator.MaxRunDuration,
			MaxCostMicroUSD: operator.MaxRunMicroUSD,
		},
		StartedAt:    started,
		FinishedAt:   &finished,
		FinishReason: reason,
		ErrorCode:    res.ErrorCode,
		Capabilities: r.capabilities,
	}
	if err := wbtruntime.RecordRun(r.ctx, r.deps.Runs, run, r.calls); err != nil {
		slog.Warn("operator: run not recorded", "key", r.rc.Key, "run_id", run.ID, "err", err)
		return false
	}
	return true
}

// The read wrappers use the mission's context and note a failed read, which the
// jobs themselves only log. [F1224-601]

type missionGTD struct {
	gtd.StoreIface
	r *missionRun
}

//nolint:contextcheck // reason: the job passes its own Background context, not the mission's
func (s missionGTD) ListActivityLogsSince(_ context.Context, since time.Time, limit int32) ([]db.ActivityLog, error) {
	out, err := s.StoreIface.ListActivityLogsSince(s.r.ctx, since, limit)
	if err != nil {
		s.r.fail(operator.CodeRead)
		return nil, fmt.Errorf("operator: read activity: %w", err)
	}
	return out, nil
}

type missionDecisions struct {
	decision.StoreIface
	r *missionRun
}

//nolint:contextcheck // reason: the job passes its own Background context, not the mission's
func (s missionDecisions) All(_ context.Context, limit int32) ([]db.Decision, error) {
	out, err := s.StoreIface.All(s.r.ctx, limit)
	if err != nil {
		s.r.fail(operator.CodeRead)
		return nil, fmt.Errorf("operator: read decisions: %w", err)
	}
	return out, nil
}

type missionKnowledge struct {
	knowledge.StoreIface
	r *missionRun
}

//nolint:contextcheck // reason: the job passes its own Background context, not the mission's
func (s missionKnowledge) List(_ context.Context, limit, offset int) ([]db.KnowledgeItem, error) {
	out, err := s.StoreIface.List(s.r.ctx, limit, offset)
	if err != nil {
		s.r.fail(operator.CodeRead)
		return nil, fmt.Errorf("operator: read knowledge: %w", err)
	}
	return out, nil
}

// missionReflector meters the model. It keeps the usage of the latest call,
// which ai.Reflector reports before it reads the reply. [F1224-599]
type missionReflector struct {
	r     *missionRun
	inner ai.ReflectorIface
	usage *aicost.RecordParams
}

func (r *missionRun) reflector() *missionReflector {
	m := &missionReflector{r: r}
	m.inner = r.deps.NewReflector(m)
	return m
}

// Record implements aicost.Recorder.
func (m *missionReflector) Record(ctx context.Context, workspaceID *uuid.UUID, p aicost.RecordParams) {
	m.usage = &p
	if m.r.deps.Ledger != nil {
		m.r.deps.Ledger.Record(ctx, workspaceID, p)
	}
}

// Propose implements ai.ReflectorIface. An input handled before, or one past the
// calls of a run, answers with no proposals instead of asking the model.
func (m *missionReflector) Propose(_ context.Context, prompt string) ([]ai.KnowledgeProposal, error) {
	r := m.r
	r.settle()
	prompt = cutRunes(prompt, operator.MaxInputRunes)
	digest := inputDigest(prompt)
	switch {
	case r.handled[digest] || slices.Contains(r.rc.Cursor, digest):
		r.skipped++
		r.markHandled(digest)
		return []ai.KnowledgeProposal{}, nil
	case r.stopErr != nil:
		return nil, fmt.Errorf("operator: run stopped: %w", r.stopErr)
	case len(r.calls) >= operator.MaxCalls:
		r.deferred++
		return []ai.KnowledgeProposal{}, nil
	}
	if err := r.rc.Allow(); err != nil {
		r.stop(err)
		return nil, fmt.Errorf("operator: call not allowed: %w", err)
	}
	proposals, err := m.ask(prompt)
	if err != nil {
		return nil, err
	}
	if proposals != nil {
		r.current = &missionInput{digest: digest}
	}
	return proposals, nil
}

// ask makes one model call, books its cost and notes it for the run record.
func (m *missionReflector) ask(prompt string) ([]ai.KnowledgeProposal, error) {
	r := m.r
	m.usage = nil
	call := wbtruntime.RecordedCall{StartedAt: time.Now(), Provider: modelProvider, Model: llm.DefaultClaudeModel}
	proposals, err := m.inner.Propose(r.ctx, prompt)
	call.FinishedAt = time.Now()

	var spent int64
	switch {
	case m.usage != nil:
		in, out := m.usage.InputTokens, m.usage.OutputTokens
		spent = operator.CallCost(m.usage.Model, in, out)
		call.Model, call.InputTokens, call.OutputTokens = m.usage.Model, int(in), int(out)
		call.CostMicroUSD, _ = aicost.CostMicroUSD(m.usage.Model, in, out) // 0: price unknown
	case r.ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		spent = operator.UnknownCallMicroUSD // cut off mid-call: it may have been charged
	}
	if serr := r.rc.AddSpend(spent); serr != nil {
		r.stop(serr)
	}

	switch {
	case err != nil:
		r.fail(operator.CodeModel)
		call.ErrorCode = operator.CodeModel
		if _, code, stopped := operator.StopReason(r.ctx, nil); stopped {
			call.ErrorCode = code
			if code == "" { // disabled
				call.ErrorCode = operator.CodeInterrupted
			}
		}
	case proposals == nil:
		r.fail(operator.CodeReply)
		call.ErrorCode = operator.CodeReply
	}
	r.calls = append(r.calls, call)
	if err != nil {
		return nil, fmt.Errorf("operator: model call: %w", err)
	}
	return proposals, nil
}

// cutRunes keeps the first limit characters of s.
func cutRunes(s string, limit int) string {
	n := 0
	for i := range s {
		if n == limit {
			return s[:i]
		}
		n++
	}
	return s
}

// inputDigest identifies an input whatever order its lines, and the words of a
// line, come in: the jobs build clusters and tag lists from maps.
func inputDigest(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		words := strings.FieldsFunc(line, func(c rune) bool { return !unicode.IsLetter(c) && !unicode.IsDigit(c) })
		sort.Strings(words)
		lines[i] = strings.Join(words, " ")
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// missionProposals is the only write of an operator: a proposal awaiting the
// user's confirmation. [F1224-600]
type missionProposals struct {
	proposal.StoreIface
	r *missionRun
}

// Create stores one proposal if the run may still write; a dry run only keeps a
// preview of it.
//
//nolint:contextcheck // reason: an allowed write outlives the run's cancellation, by design
func (s missionProposals) Create(_ context.Context, p proposal.CreateParams) (*db.PendingProposal, error) {
	r := s.r
	if r.rc.DryRun {
		r.preview = append(r.preview, previewItem(p))
		return &db.PendingProposal{}, nil
	}
	if r.current != nil {
		r.current.attempted++
	}
	if err := r.rc.CanWrite(); err != nil {
		r.stop(err)
		return nil, fmt.Errorf("operator: write not allowed: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), missionWriteTimeout)
	defer cancel()
	started := time.Now()
	row, err := s.StoreIface.Create(ctx, p)
	r.audit(started, err == nil)
	if err != nil {
		r.fail(operator.CodeWrite)
		return nil, fmt.Errorf("operator: store proposal: %w", err)
	}
	r.proposals++
	if r.current != nil {
		r.current.stored++
	}
	return row, nil
}

// audit writes the runtime_actions row of one write and keeps it for the trace.
// Neither holds anything the model wrote.
func (r *missionRun) audit(started time.Time, ok bool) {
	finished := time.Now()
	a := capability.Action{
		ID:                uuid.New(),
		RunID:             r.rc.RunID,
		Capability:        r.action,
		CapabilityVersion: "1",
		EffectClass:       policy.EffectWriteReversible,
		RiskTier:          risk.T3,
		Status:            capability.StatusExecuted,
		StartedAt:         started,
		FinishedAt:        &finished,
	}
	if !ok {
		a.Status, a.ErrorCode = capability.StatusFailed, operator.CodeWrite
	}
	r.capabilities = append(r.capabilities, wbtruntime.CapabilityRecord{Turn: len(r.calls), Outcome: capability.Outcome{
		ActionID: a.ID, Capability: a.Capability, Version: a.CapabilityVersion, EffectClass: a.EffectClass,
		RiskTier: a.RiskTier, Status: a.Status, ErrorCode: a.ErrorCode, StartedAt: started, FinishedAt: finished,
	}})
	if r.deps.Actions == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), missionWriteTimeout)
	defer cancel()
	if err := r.deps.Actions.Create(ctx, a); err != nil {
		slog.Warn("operator: action not recorded", "key", r.rc.Key, "run_id", a.RunID, "err", err)
	}
}

// previewItem reads the two payloads the jobs build: knowledge and playbook.
func previewItem(p proposal.CreateParams) operator.PreviewItem {
	var v struct {
		Title          string `json:"title"`
		Content        string `json:"content"`
		TriggerPattern string `json:"trigger_pattern"`
		ActionTemplate string `json:"action_template"`
	}
	if err := json.Unmarshal(p.Payload, &v); err != nil {
		slog.Warn("operator: preview payload not read", "type", p.Type, "err", err)
	}
	if p.Type == proposal.TypePlaybook {
		v.Title, v.Content = v.TriggerPattern, v.ActionTemplate
	}
	return operator.PreviewItem{Type: string(p.Type), Title: v.Title, Content: v.Content}
}
