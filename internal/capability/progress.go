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

	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v2/internal/risk"
	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
)

const (
	defaultProgressLimit = 10
	maxProgressLimit     = 20
	// maxProgressRunes stays under the 4000 the conversation loop gives all
	// tool results together.
	maxProgressRunes = 3500
	// moreLineRunes is held back per block for "(N more not shown)".
	moreLineRunes = 24
)

// The sections a caller may ask for.
const (
	sectionAll     = "all"
	sectionDoing   = "doing"
	sectionWaiting = "waiting"
	sectionDone    = "done_today"
	sectionVersion = "version"
)

const getProgressDescription = "Read the user's current work: in-progress tasks, items waiting on the user, " +
	"tasks completed today, and the running server version."

const getProgressSchema = `{"type":"object","properties":{` +
	`"section":{"type":"string","enum":["all","doing","waiting","done_today","version"]},` +
	`"limit":{"type":"integer","minimum":1,"maximum":20}},` +
	`"additionalProperties":false}`

var errProgressArgs = errors.New("get_progress: invalid arguments")

// progressArgs is the canonical form of the arguments; the field order is the
// sorted key order.
type progressArgs struct {
	Limit   int    `json:"limit"`
	Section string `json:"section"`
}

// ProgressSource is the shared "what is going on" query; *today.Service is it.
type ProgressSource interface {
	Build(ctx context.Context, now time.Time) today.Snapshot
}

type getProgress struct{ src ProgressSource }

// NewGetProgress registers the get_progress capability, a read of the same
// snapshot GET /api/today serves. [F1224-274] [F1224-275]
func NewGetProgress(src ProgressSource) Registration {
	return Registration{
		Capability:  getProgress{src: src},
		Description: getProgressDescription,
		InputSchema: json.RawMessage(getProgressSchema),
		Normalize:   normalizeProgressArgs,
	}
}

func (c getProgress) Spec() Spec {
	return Spec{
		Name:             "get_progress",
		Version:          "1",
		EffectClass:      policy.EffectRead,
		RiskTier:         risk.T0,
		Timeout:          2 * time.Second,
		Idempotency:      IdempotencyRetrySafe,
		VerificationMode: VerificationNone,
	}
}

// decodeArgsObject reads exactly one JSON object (or nothing). The UTF-8 check
// runs on the raw bytes because encoding/json silently repairs them.
func decodeArgsObject(raw json.RawMessage) (map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, errProgressArgs
	}
	var fields map[string]any
	if len(bytes.TrimSpace(raw)) == 0 {
		return fields, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&fields); err != nil {
		return nil, errProgressArgs
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errProgressArgs
	}
	return fields, nil
}

// normalizeProgressArgs matches keys exactly, which a struct decode would not
// do. null keeps the default. [F1224-274]
func normalizeProgressArgs(raw json.RawMessage) (json.RawMessage, error) {
	fields, err := decodeArgsObject(raw)
	if err != nil {
		return nil, err
	}
	args := progressArgs{Limit: defaultProgressLimit, Section: sectionAll}
	for key, value := range fields {
		var ok bool
		switch key {
		case "limit":
			ok = args.setLimit(value)
		case "section":
			ok = args.setSection(value)
		}
		if !ok {
			return nil, errProgressArgs
		}
	}
	out, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("get_progress: encode arguments: %w", err)
	}
	return out, nil
}

func (a *progressArgs) setLimit(value any) bool {
	if value == nil {
		return true
	}
	number, ok := value.(json.Number)
	if !ok {
		return false
	}
	n, err := number.Int64()
	if err != nil || n < 1 || n > maxProgressLimit {
		return false
	}
	a.Limit = int(n)
	return true
}

func (a *progressArgs) setSection(value any) bool {
	if value == nil {
		return true
	}
	s, ok := value.(string)
	if !ok {
		return false
	}
	switch s {
	case sectionAll, sectionDoing, sectionWaiting, sectionDone, sectionVersion:
		a.Section = s
		return true
	}
	return false
}

// Execute implements Capability.
func (c getProgress) Execute(ctx context.Context, req Request) (Result, error) {
	var args progressArgs
	if err := json.Unmarshal(req.Args, &args); err != nil {
		return Result{}, fmt.Errorf("get_progress: %w", err)
	}
	return Result{Evidence: renderProgress(c.src.Build(ctx, time.Now()), args)}, nil
}

// progressBlock is one list as text.
type progressBlock struct {
	heading string
	note    string // "none" or "unavailable", instead of rows
	total   int
	rows    []string
	shown   int
	full    bool // the next row did not fit
}

func newProgressBlock[T any](name string, b today.Bucket[T], limit int, row func(T) (string, bool)) *progressBlock {
	out := &progressBlock{total: b.Total}
	switch {
	case b.Error != "":
		out.heading, out.note, out.total = name+" (total unavailable):", "unavailable", 0
		return out
	case b.Truncated:
		out.heading = fmt.Sprintf("%s (total %d, list incomplete):", name, b.Total)
	default:
		out.heading = fmt.Sprintf("%s (total %d):", name, b.Total)
	}
	if b.Total == 0 {
		out.note = "none"
	}
	for _, item := range b.Items[:min(len(b.Items), limit)] {
		title, isStale := row(item)
		if isStale {
			title += " [stale]"
		}
		out.rows = append(out.rows, "- "+title)
	}
	return out
}

func progressBlocks(s today.Snapshot, args progressArgs) []*progressBlock {
	wanted := func(section string) bool { return args.Section == sectionAll || args.Section == section }
	var blocks []*progressBlock
	if wanted(sectionDoing) {
		blocks = append(blocks, newProgressBlock("Doing", s.Doing, args.Limit,
			func(i today.DoingItem) (string, bool) { return i.Title, i.Stale }))
	}
	if wanted(sectionWaiting) {
		blocks = append(blocks, newProgressBlock("Waiting on you", s.Waiting, args.Limit,
			func(i today.WaitingItem) (string, bool) { return i.Title, i.Stale }))
	}
	if wanted(sectionDone) {
		blocks = append(blocks, newProgressBlock("Done today", s.DoneToday, args.Limit,
			func(i today.DoneItem) (string, bool) { return i.Title, false }))
	}
	return blocks
}

// allocateRows gives the rows out one per block in turn, so that every block
// gets a share of the budget that is left.
func allocateRows(blocks []*progressBlock, budget int) {
	for progressed := true; progressed; {
		progressed = false
		for _, b := range blocks {
			if b.full || b.shown == len(b.rows) {
				continue
			}
			cost := utf8.RuneCountInString(b.rows[b.shown]) + 1
			if cost > budget {
				b.full = true
				continue
			}
			budget -= cost
			b.shown++
			progressed = true
		}
	}
}

// renderProgress writes the evidence. The headings, totals and version line are
// always there; rows fill what is left of maxProgressRunes. [F1224-274]
func renderProgress(s today.Snapshot, args progressArgs) string {
	asOf := "as of " + s.At.Format("2006-01-02 15:04") + " " + today.Timezone
	version := ""
	if args.Section == sectionAll || args.Section == sectionVersion {
		version = fmt.Sprintf("Server version: %s (commit %s, built %s)",
			s.Version.Version, s.Version.Commit, s.Version.BuildDate)
	}
	blocks := progressBlocks(s, args)
	used := utf8.RuneCountInString(asOf) + utf8.RuneCountInString(version) + 1
	for _, b := range blocks {
		used += utf8.RuneCountInString(b.heading) + utf8.RuneCountInString(b.note) + 2 + moreLineRunes
	}
	allocateRows(blocks, maxProgressRunes-used)

	lines := []string{asOf}
	for _, b := range blocks {
		lines = append(lines, b.heading)
		if b.note != "" {
			lines = append(lines, b.note)
		}
		lines = append(lines, b.rows[:b.shown]...)
		if more := b.total - b.shown; more > 0 {
			lines = append(lines, fmt.Sprintf("(%d more not shown)", more))
		}
	}
	if version != "" {
		lines = append(lines, version)
	}
	return strings.Join(lines, "\n")
}
