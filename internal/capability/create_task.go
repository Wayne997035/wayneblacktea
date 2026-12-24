package capability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v2/internal/risk"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
	"github.com/google/uuid"
)

const createTaskName = "create_task"

const (
	maxTaskTitleRunes       = 200
	maxTaskDescriptionRunes = 2000
)

const createTaskDescription = "Propose creating one task. Nothing is created until the user approves on screen. " +
	"due_date is optional and must be YYYY-MM-DD; resolve relative dates using the dates listed in the system " +
	"prompt, and omit it if the user gave no date."

const createTaskSchema = `{"type":"object","properties":{` +
	`"title":{"type":"string","minLength":1,"maxLength":200},` +
	`"description":{"type":"string","maxLength":2000},` +
	`"due_date":{"type":"string","description":"YYYY-MM-DD"}},` +
	`"required":["title"],"additionalProperties":false}`

var (
	errCreateTaskArgs = errors.New("create_task: invalid arguments")
	errApprovalOnly   = errors.New("create_task: runs only through an approval")
)

var dueDateShape = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// taipei is the zone "today" is counted in; no daylight saving, so a fixed
// offset is exact.
var taipei = time.FixedZone(today.Timezone, 8*60*60)

var _ Approvable = createTask{}

// createTaskArgs is the canonical form of the arguments; the field order is the
// sorted key order.
type createTaskArgs struct {
	Description string `json:"description,omitempty"`
	DueDate     string `json:"due_date,omitempty"`
	Title       string `json:"title"`
}

type createTask struct {
	now func() time.Time
}

// NewCreateTask registers create_task, a task the user must approve before it
// exists. now decides what "today" is; nil means time.Now.
func NewCreateTask(now func() time.Time) Registration {
	if now == nil {
		now = time.Now
	}
	c := createTask{now: now}
	return Registration{
		Capability:  c,
		Description: createTaskDescription,
		InputSchema: json.RawMessage(createTaskSchema),
		Normalize:   c.normalize,
	}
}

func (createTask) Spec() Spec {
	return Spec{
		Name:             createTaskName,
		Version:          "1",
		EffectClass:      policy.EffectWriteReversible,
		RiskTier:         risk.T3,
		Timeout:          5 * time.Second,
		Idempotency:      IdempotencyNone,
		VerificationMode: VerificationNone,
	}
}

// Execute always fails: the only way to create the task is Apply.
func (createTask) Execute(context.Context, Request) (Result, error) {
	return Result{}, errApprovalOnly
}

// normalize is the check at proposal time: Canonical plus "the due date is not
// before today in Taipei", which a model gets wrong far more often than a user
// wants it. [F1224-300]
func (c createTask) normalize(raw json.RawMessage) (json.RawMessage, error) {
	args, canonical, err := parseCreateTask(raw)
	if err != nil {
		return nil, err
	}
	if args.DueDate != "" && args.DueDate < c.now().In(taipei).Format(time.DateOnly) {
		return nil, errCreateTaskArgs
	}
	return canonical, nil
}

// Canonical implements Approvable. It never looks at the clock: a card made
// before midnight must still be approvable after it. [F1224-300]
func (createTask) Canonical(raw json.RawMessage) (json.RawMessage, error) {
	_, canonical, err := parseCreateTask(raw)
	return canonical, err
}

// Apply implements Approvable. A due date is stored as that day at 00:00 UTC,
// like the web quick-add. [F1224-293]
func (createTask) Apply(ctx context.Context, w TxWriter, req Request) (uuid.UUID, error) {
	args, _, err := parseCreateTask(req.Args)
	if err != nil {
		return uuid.Nil, err
	}
	params := gtd.CreateTaskParams{Title: args.Title, Description: args.Description}
	if args.DueDate != "" {
		due, err := time.Parse(time.DateOnly, args.DueDate)
		if err != nil {
			return uuid.Nil, errCreateTaskArgs
		}
		params.DueDate = &due
	}
	id, err := w.CreateTask(ctx, params)
	if err != nil {
		return uuid.Nil, fmt.Errorf("create_task: %w", err)
	}
	return id, nil
}

// Proposed words the sentence shown instead of a model answer. [F1224-302]
func (createTask) Proposed(raw json.RawMessage) string {
	args, _, err := parseCreateTask(raw)
	if err != nil {
		return genericProposal
	}
	due := ""
	if args.DueDate != "" {
		due = " (due " + args.DueDate + ")"
	}
	return `Proposed creating the task "` + args.Title + `"` + due +
		". Nothing is created until the user approves it on screen."
}

// parseCreateTask checks the model's JSON and returns it with its canonical
// form. Accepted text is kept exactly as sent. [F1224-299]
func parseCreateTask(raw json.RawMessage) (createTaskArgs, json.RawMessage, error) {
	fields, err := createTaskFields(raw)
	if err != nil {
		return createTaskArgs{}, nil, err
	}
	var args createTaskArgs
	for key, value := range fields {
		s, isString := value.(string)
		if !isString && (value != nil || key == "title") {
			return createTaskArgs{}, nil, errCreateTaskArgs
		}
		switch key {
		case "title":
			args.Title = s
		case "description":
			args.Description = s
		case "due_date":
			args.DueDate = s
		default:
			return createTaskArgs{}, nil, errCreateTaskArgs
		}
	}
	if strings.TrimSpace(args.Title) == "" || !shownText(args.Title, maxTaskTitleRunes, false) ||
		!shownText(args.Description, maxTaskDescriptionRunes, true) || !validDueDate(args.DueDate) {
		return createTaskArgs{}, nil, errCreateTaskArgs
	}
	canonical, err := json.Marshal(args)
	if err != nil {
		return createTaskArgs{}, nil, errCreateTaskArgs
	}
	return args, canonical, nil
}

// createTaskFields decodes exactly one JSON object. The UTF-8 check runs on the
// raw bytes because encoding/json silently repairs them.
func createTaskFields(raw json.RawMessage) (map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, errCreateTaskArgs
	}
	var fields map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&fields); err != nil {
		return nil, errCreateTaskArgs
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errCreateTaskArgs
	}
	return fields, nil
}

func validDueDate(s string) bool {
	if s == "" {
		return true
	}
	if !dueDateShape.MatchString(s) {
		return false
	}
	_, err := time.Parse(time.DateOnly, s)
	return err == nil
}

// shownText reports whether everything in s shows on screen, so the card and
// the stored task cannot differ: at most maxRunes, no boundary marker, and no
// hidden rune except the ones ordinary text needs. [F1224-299]
func shownText(s string, maxRunes int, newlines bool) bool {
	runes := []rune(s)
	if len(runes) > maxRunes || safetext.NeutralizeBoundaryMarkers(s) != s {
		return false
	}
	for i, r := range runes {
		if safetext.IsHidden(r) && (!newlines || r != '\n') && !joins(runes, i) {
			return false
		}
	}
	return true
}

// joins reports whether the hidden rune at i is part of a visible character: a
// presentation selector after one, or a zero width joiner between two (emoji
// sequences).
func joins(runes []rune, i int) bool {
	visibleAt := func(j int) bool {
		return j >= 0 && j < len(runes) && !safetext.IsHidden(runes[j]) && !unicode.IsSpace(runes[j])
	}
	switch runes[i] {
	case '\ufe0e', '\ufe0f':
		return visibleAt(i - 1)
	case '\u200d':
		return (visibleAt(i-1) || (i > 0 && runes[i-1] == '\ufe0f')) && visibleAt(i+1)
	default:
		return false
	}
}
