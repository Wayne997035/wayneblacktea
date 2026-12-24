package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/arch"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
)

// getArchStore serves one fixed snapshot from GetSnapshot.
type getArchStore struct {
	recordingArchStore
	snapshot *arch.Snapshot
}

func (s *getArchStore) GetSnapshot(context.Context, string) (*arch.Snapshot, error) {
	return s.snapshot, nil
}

// archCapResponse is the get_project_arch JSON subset these tests read. The
// flag is a pointer so an ABSENT key is distinguishable from false.
type archCapResponse struct {
	Summary          string `json:"summary"`
	SummaryTruncated *bool  `json:"summary_truncated"`
}

func callGetProjectArchSummary(t *testing.T, summary string, extra map[string]any) (archCapResponse, string) {
	t.Helper()
	srv := &Server{arch: &getArchStore{snapshot: &arch.Snapshot{ID: "1", Slug: "repo", Summary: summary, LastCommitSHA: "abc"}}}
	args := map[string]any{"slug": "repo"}
	for k, v := range extra {
		args[k] = v
	}
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = args
	res, err := srv.handleGetProjectArch(context.Background(), req)
	if err != nil {
		t.Fatalf("handleGetProjectArch: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", resultText(res))
	}
	var out archCapResponse
	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
		t.Fatalf("unmarshal: %v (%.200s)", err, resultText(res))
	}
	return out, resultText(res)
}

// archSummaryBody strips the PROJECT ARCH fence and returns the text between the markers.
func archSummaryBody(t *testing.T, fenced string) string {
	t.Helper()
	if !strings.HasPrefix(fenced, archSnapshotBoundaryStart) || !strings.HasSuffix(fenced, archSnapshotBoundaryEnd) {
		t.Fatalf("summary is not fenced: %.120q", fenced)
	}
	return strings.TrimSuffix(strings.TrimPrefix(fenced, archSnapshotBoundaryStart), archSnapshotBoundaryEnd)
}

// [F1210-04]
func TestGetProjectArch_SummaryCappedByDefault(t *testing.T) {
	t.Parallel()
	out, _ := callGetProjectArchSummary(t, strings.Repeat("a", 5000), nil)
	body := archSummaryBody(t, out.Summary)
	// Literal on purpose: the requirement is 1,200 runes + 1 clip marker.
	if n := utf8.RuneCountInString(body); n > 1201 {
		t.Errorf("summary body is %d runes, want <= 1201", n)
	}
	if !strings.HasSuffix(body, safetext.ClipMarker) {
		t.Error("clipped summary has no visible clip marker")
	}
	if out.SummaryTruncated == nil || !*out.SummaryTruncated {
		t.Error("summary_truncated must be true when the summary was clipped")
	}
}

// [F1210-04]
func TestGetProjectArch_SummaryCapBoundary(t *testing.T) {
	t.Parallel()
	exact := strings.Repeat("b", 1200)
	out, _ := callGetProjectArchSummary(t, exact, nil)
	if got := archSummaryBody(t, out.Summary); got != exact {
		t.Errorf("a 1,200-rune summary must come back byte-for-byte, got %d runes", utf8.RuneCountInString(got))
	}
	if out.SummaryTruncated != nil {
		t.Error("summary_truncated key must be ABSENT at exactly 1,200 runes")
	}

	over, _ := callGetProjectArchSummary(t, strings.Repeat("b", 1201), nil)
	if got := archSummaryBody(t, over.Summary); !strings.HasSuffix(got, safetext.ClipMarker) {
		t.Error("a 1,201-rune summary must be clipped")
	}
	if over.SummaryTruncated == nil || !*over.SummaryTruncated {
		t.Error("summary_truncated must be true at 1,201 runes")
	}
}

// [F1210-04]
func TestGetProjectArch_CJKSummaryCappedByRunes(t *testing.T) {
	t.Parallel()
	out, _ := callGetProjectArchSummary(t, strings.Repeat("測", 3000), nil)
	body := archSummaryBody(t, out.Summary)
	n := utf8.RuneCountInString(body)
	if n > 1201 {
		t.Errorf("CJK summary body is %d runes, want <= 1201", n)
	}
	if n < 1200 {
		t.Errorf("CJK summary body is %d runes, want 1200 kept (a byte cap would keep ~400)", n)
	}
}

// [F1210-04]
func TestGetProjectArch_IncludeFullSummary(t *testing.T) {
	t.Parallel()
	full := strings.Repeat("c", 8000)
	out, _ := callGetProjectArchSummary(t, full, map[string]any{"include_full_summary": true})
	if got := archSummaryBody(t, out.Summary); got != full {
		t.Errorf("include_full_summary=true must return the whole summary, got %d runes", utf8.RuneCountInString(got))
	}
	if out.SummaryTruncated != nil {
		t.Error("summary_truncated key must be absent when the full summary is returned")
	}
}

// [F1210-04]
func TestGetProjectArch_TruncatedKeepsFence(t *testing.T) {
	t.Parallel()
	out, _ := callGetProjectArchSummary(t, strings.Repeat("d", 5000), nil)
	if c := strings.Count(out.Summary, safetext.ArchSnapshotMarkerEnd); c != 1 {
		t.Errorf("end marker appears %d times, want exactly 1", c)
	}
	if !strings.HasSuffix(out.Summary, safetext.ArchSnapshotMarkerEnd) {
		t.Error("end marker must be the last thing in the summary field (clip must run before fencing)")
	}
}

// [F1210-04]
func TestGetProjectArch_ClipThenNeutralise(t *testing.T) {
	t.Parallel()
	marker := safetext.ArchSnapshotMarkerEnd
	runes := []rune(strings.Repeat("e", 5000))
	head := append([]rune{}, runes[:100]...)
	summary := string(head) + marker + string(runes[100:1500]) + marker + string(runes[1500:])
	out, raw := callGetProjectArchSummary(t, summary, nil)
	body := archSummaryBody(t, out.Summary)
	if strings.Contains(body, marker) {
		t.Error("a raw end marker survived inside the summary body")
	}
	if c := strings.Count(body, safetext.BoundaryMarkerPlaceholder); c != 1 {
		t.Errorf("placeholder count = %d, want exactly 1 (head marker neutralised, tail marker clipped away)", c)
	}
	if c := strings.Count(raw, marker); c != 1 {
		t.Errorf("response carries %d raw end markers, want only the real fence (1)", c)
	}
}

// [F1210-04]
func TestMCPInstructions_ArchTruncationClause(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"summary_truncated", "include_full_summary", "upsert_project_arch"} {
		if !strings.Contains(mcpInstructions, want) {
			t.Errorf("mcpInstructions lost the arch truncation clause: missing %q", want)
		}
	}
}

func registeredToolDescription(t *testing.T, name string) (string, map[string]any) {
	t.Helper()
	_, ms := newTestMCPServer(t)
	st, ok := ms.ListTools()[name]
	if !ok {
		t.Fatalf("tool %q is not registered", name)
	}
	props := map[string]any{}
	for k, v := range st.Tool.InputSchema.Properties {
		if m, ok := v.(map[string]any); ok {
			props[k] = m["description"]
		}
	}
	return st.Tool.Description, props
}

// [F1210-04]
func TestGetProjectArchDescription_ForbidsTruncatedWriteBack(t *testing.T) {
	t.Parallel()
	desc, props := registeredToolDescription(t, "get_project_arch")
	for _, want := range []string{"summary_truncated", "include_full_summary", "NEVER", "upsert_project_arch"} {
		if !strings.Contains(desc, want) {
			t.Errorf("get_project_arch description missing %q: %s", want, desc)
		}
	}
	if _, ok := props["include_full_summary"]; !ok {
		t.Error("get_project_arch must declare the include_full_summary parameter")
	}
}

// [F1210-04]
func TestUpsertProjectArchSummaryParam_WarnsTruncated(t *testing.T) {
	t.Parallel()
	_, props := registeredToolDescription(t, "upsert_project_arch")
	d, _ := props["summary"].(string)
	if !strings.Contains(d, "summary_truncated") {
		t.Errorf("upsert_project_arch summary param must warn about summary_truncated, got %q", d)
	}
}
