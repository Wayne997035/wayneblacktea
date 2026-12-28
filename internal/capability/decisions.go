package capability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v3/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v3/internal/risk"
	"github.com/Wayne997035/wayneblacktea/v3/internal/safetext"
)

const (
	defaultDecisionLimit = 10
	maxDecisionLimit     = 20
	maxRepoNameRunes     = 200
	maxTitleRunes        = 200
	maxDecisionRunes     = 500
)

const listRecentDecisionsSchema = `{"type":"object","properties":{` +
	`"limit":{"type":"integer","minimum":1,"maximum":20},` +
	`"repo_name":{"type":"string","maxLength":200}},` +
	`"additionalProperties":false}`

var errDecisionArgs = errors.New("list_recent_decisions: invalid arguments")

// decisionArgs is the canonical form of the arguments; the field order is the
// sorted key order.
type decisionArgs struct {
	Limit    int32  `json:"limit"`
	RepoName string `json:"repo_name,omitempty"`
}

type listRecentDecisions struct {
	src decision.StoreIface
}

// NewListRecentDecisions registers the list_recent_decisions capability, a
// read of the most recent decisions. [F1224-10]
func NewListRecentDecisions(src decision.StoreIface) Registration {
	return Registration{
		Capability:  listRecentDecisions{src: src},
		Description: "List the most recent recorded decisions, optionally for one repository.",
		InputSchema: json.RawMessage(listRecentDecisionsSchema),
		Normalize:   normalizeDecisionArgs,
	}
}

func (c listRecentDecisions) Spec() Spec {
	return Spec{
		Name:             "list_recent_decisions",
		Version:          "1",
		EffectClass:      policy.EffectRead,
		RiskTier:         risk.T0,
		Timeout:          2 * time.Second,
		Idempotency:      IdempotencyRetrySafe,
		VerificationMode: VerificationNone,
	}
}

// normalizeDecisionArgs validates the model's JSON and returns its canonical
// form. Keys are matched exactly, which a struct decode would not do. The UTF-8
// check runs on the raw bytes because encoding/json silently repairs them.
// [F1224-18]
func normalizeDecisionArgs(raw json.RawMessage) (json.RawMessage, error) {
	if !utf8.Valid(raw) {
		return nil, errDecisionArgs
	}
	var fields map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&fields); err != nil {
			return nil, errDecisionArgs
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return nil, errDecisionArgs
		}
	}
	args := decisionArgs{Limit: defaultDecisionLimit}
	for key, value := range fields {
		var ok bool
		switch key {
		case "limit":
			ok = args.setLimit(value)
		case "repo_name":
			ok = args.setRepoName(value)
		}
		if !ok {
			return nil, errDecisionArgs
		}
	}
	out, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("list_recent_decisions: encode arguments: %w", err)
	}
	return out, nil
}

// setLimit applies a decoded "limit"; null keeps the default.
func (a *decisionArgs) setLimit(value any) bool {
	if value == nil {
		return true
	}
	number, ok := value.(json.Number)
	if !ok {
		return false
	}
	n, err := number.Int64()
	if err != nil || n < 1 || n > maxDecisionLimit {
		return false
	}
	a.Limit = int32(n)
	return true
}

// setRepoName applies a decoded "repo_name"; null and blank mean none.
func (a *decisionArgs) setRepoName(value any) bool {
	if value == nil {
		return true
	}
	s, ok := value.(string)
	if !ok {
		return false
	}
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxRepoNameRunes || strings.ContainsRune(s, 0) {
		return false
	}
	a.RepoName = s
	return true
}

// Execute implements Capability.
func (c listRecentDecisions) Execute(ctx context.Context, req Request) (Result, error) {
	var args decisionArgs
	if err := json.Unmarshal(req.Args, &args); err != nil {
		return Result{}, fmt.Errorf("list_recent_decisions: %w", err)
	}
	var (
		rows []db.Decision
		err  error
	)
	if args.RepoName != "" {
		rows, err = c.src.ByRepo(ctx, args.RepoName, args.Limit, 0)
	} else {
		rows, err = c.src.All(ctx, args.Limit)
	}
	if err != nil {
		return Result{}, fmt.Errorf("list_recent_decisions: %w", err)
	}
	return Result{Evidence: renderDecisions(rows)}, nil
}

var lineBreaks = strings.NewReplacer(
	"\n", " ", "\r", " ", "\v", " ", "\f", " ", "\u0085", " ", "\u2028", " ", "\u2029", " ",
)

// oneLine makes stored text safe to put in one evidence line. Line breaks are
// replaced first, so a marker split across lines is whole when ClipSafe looks
// for it. [F1224-19]
func oneLine(s string, maxRunes int) string {
	return safetext.ClipSafe(lineBreaks.Replace(s), maxRunes)
}

// renderDecisions writes one line per decision.
func renderDecisions(rows []db.Decision) string {
	if len(rows) == 0 {
		return "no decisions found"
	}
	lines := make([]string, 0, len(rows))
	for _, d := range rows {
		repo := "-"
		if d.RepoName.Valid && d.RepoName.String != "" {
			repo = oneLine(d.RepoName.String, maxRepoNameRunes)
		}
		lines = append(lines, fmt.Sprintf("- %s [%s] %s: %s", d.CreatedAt.Time.UTC().Format(time.DateOnly), repo,
			oneLine(d.Title, maxTitleRunes), oneLine(d.Decision, maxDecisionRunes)))
	}
	return strings.Join(lines, "\n")
}
