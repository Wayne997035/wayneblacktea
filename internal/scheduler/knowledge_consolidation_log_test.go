package scheduler

// [F1213-66] Pins: the knowledge-consolidation job never logs a cluster's
// shared tags. Tags are stored user text, so the log carries only their count
// (key shared_tag_count).
//
//   - 66-a TestKnowledgeConsolidation_AIFailureLogOmitsSharedTags
//   - 66-b TestKnowledgeConsolidation_ProposalFailureLogOmitsSharedTags
//   - 66-c TestKnowledgeConsolidationLogsOmitSharedTags + TestSharedTagsScanFixtures
//     (the marshal-failure callback cannot be triggered without changing
//     product code, so a syntax-tree scan guards that call site too)

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
)

const fenceBSecretTag = "secret-tag-xyz"

func TestKnowledgeConsolidation_AIFailureLogOmitsSharedTags(t *testing.T) {
	buf := captureSlogWarn(t)

	items := makeKnowledgeItems([]string{fenceBSecretTag, "go"}, 3)
	deps := makeKnowledgeConsolidationDeps(
		&stubKnowledgeStore{items: items},
		&stubProposalStore{},
		&stubReflector{propErr: errors.New("haiku rate limit")},
	)
	runKnowledgeConsolidation(deps)

	out := buf.String()
	if !strings.Contains(out, "knowledge consolidation: AI proposal failed") {
		t.Fatalf("expected the AI failure warning, got: %s", out)
	}
	if !strings.Contains(out, "shared_tag_count=2") {
		t.Errorf("log must carry shared_tag_count=2, got: %s", out)
	}
	if strings.Contains(out, fenceBSecretTag) {
		t.Errorf("log must not carry the shared tag text %q, got: %s", fenceBSecretTag, out)
	}
	if strings.Contains(out, "tags=") {
		t.Errorf("log must not carry a tags= field, got: %s", out)
	}
}

func TestKnowledgeConsolidation_ProposalFailureLogOmitsSharedTags(t *testing.T) {
	buf := captureSlogWarn(t)

	items := makeKnowledgeItems([]string{fenceBSecretTag, "go"}, 3)
	deps := makeKnowledgeConsolidationDeps(
		&stubKnowledgeStore{items: items},
		&stubProposalStore{createErr: errors.New("DB write failed")},
		&stubReflector{proposals: []ai.KnowledgeProposal{{Title: p230SecretTitle, Content: "c"}}},
	)
	runKnowledgeConsolidation(deps)

	out := buf.String()
	if !strings.Contains(out, "knowledge consolidation: creating pending proposal failed") {
		t.Fatalf("expected the proposal failure warning, got: %s", out)
	}
	if !strings.Contains(out, "shared_tag_count=2") {
		t.Errorf("log must carry shared_tag_count=2, got: %s", out)
	}
	if !strings.Contains(out, "title_len=") {
		t.Errorf("log must keep title_len, got: %s", out)
	}
	if strings.Contains(out, fenceBSecretTag) {
		t.Errorf("log must not carry the shared tag text %q, got: %s", fenceBSecretTag, out)
	}
	if strings.Contains(out, "tags=") {
		t.Errorf("log must not carry a tags= field, got: %s", out)
	}
}

// fenceBSharedTagsLeaks returns "name:line" for every slog call in src whose
// arguments mention sharedTags outside a len(...) call.
func fenceBSharedTagsLeaks(t *testing.T, name, src string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, isSel := call.Fun.(*ast.SelectorExpr)
		if !isSel {
			return true
		}
		if x, isIdent := sel.X.(*ast.Ident); !isIdent || x.Name != "slog" {
			return true
		}
		for _, a := range call.Args {
			if fenceBMentionsSharedTags(a) {
				out = append(out, fmt.Sprintf("%s:%d", name, fset.Position(call.Pos()).Line))
				return false
			}
		}
		return true
	})
	return out
}

func fenceBMentionsSharedTags(arg ast.Expr) bool {
	found := false
	ast.Inspect(arg, func(n ast.Node) bool {
		if found {
			return false
		}
		if c, ok := n.(*ast.CallExpr); ok {
			if id, isIdent := c.Fun.(*ast.Ident); isIdent && id.Name == "len" {
				return false
			}
		}
		switch v := n.(type) {
		case *ast.Ident:
			found = v.Name == "sharedTags"
		case *ast.SelectorExpr:
			found = v.Sel != nil && v.Sel.Name == "sharedTags"
		}
		return !found
	})
	return found
}

func TestSharedTagsScanFixtures(t *testing.T) {
	const head = "package p\nfunc f(cl struct{ sharedTags []string }) {\n"
	cases := []struct {
		name string
		body string
		hits int
	}{
		{"raw tags value is flagged", `slog.Warn("x", "tags", cl.sharedTags)`, 1},
		{"bare identifier is flagged", "sharedTags := cl.sharedTags\n\tslog.Warn(\"x\", \"tags\", sharedTags)", 1},
		{"count via len is fine", `slog.Warn("x", "shared_tag_count", len(cl.sharedTags))`, 0},
		{"unrelated call is fine", `slog.Warn("x", "k", "literal")`, 0},
		{"non-slog call is ignored", `other.Warn("x", "tags", cl.sharedTags)`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := fenceBSharedTagsLeaks(t, "fixture.go", head+"\t"+tc.body+"\n}\n")
			if len(got) != tc.hits {
				t.Errorf("hits = %v, want %d", got, tc.hits)
			}
		})
	}
}

func TestKnowledgeConsolidationLogsOmitSharedTags(t *testing.T) {
	const path = "knowledge_consolidation.go"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if leaks := fenceBSharedTagsLeaks(t, path, string(raw)); len(leaks) != 0 {
		t.Errorf("slog calls must not log sharedTags (use len), found at: %s", strings.Join(leaks, ", "))
	}
}
