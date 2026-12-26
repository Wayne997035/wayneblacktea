package scheduler

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-co-op/gocron/v2"
)

// handedOverJobs are the four weekly jobs the operators took over.
var handedOverJobs = []string{
	"saturday-reflection", "saturday-consolidation",
	"sunday-knowledge-consolidation", "sunday-playbook-promoter",
}

const operatorTickJob = "operator-tick"

// jobNames counts the registered jobs by name.
func jobNames(sc *Scheduler) map[string]int {
	out := map[string]int{}
	for _, j := range sc.s.Jobs() {
		out[j.Name()]++
	}
	return out
}

// [F1224-603] With every dependency present the four old jobs are gone, what
// stays is registered once, and nothing calls the old code another way.
// [F1224-609] The job table of docs/architecture.md says the same.
func TestScheduler_OperatorHandoff_NoDoubleRegistration(t *testing.T) {
	full := func(reflector *stubReflector) map[string]int {
		t.Helper()
		var sc *Scheduler
		var err error
		if reflector != nil {
			sc, err = New(&stubLearningStore{}, nil, nil, nil, &stubReviewer{},
				&stubGTDStore{}, &stubDecisionStore{}, &stubProposalStore{}, reflector,
				&stubSnapshotStore{}, &stubSnapshotGen{}, nil, nil, &stubPlaybookStore{}, nil, &stubKnowledgeStore{})
		} else {
			// A nil *stubReflector in the interface would not be nil.
			sc, err = New(&stubLearningStore{}, nil, nil, nil, &stubReviewer{},
				&stubGTDStore{}, &stubDecisionStore{}, &stubProposalStore{}, nil,
				&stubSnapshotStore{}, &stubSnapshotGen{}, nil, nil, &stubPlaybookStore{}, nil, &stubKnowledgeStore{})
		}
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(sc.Stop)
		if err := sc.WithOperatorTick(func(context.Context) {}); err != nil {
			t.Fatalf("WithOperatorTick: %v", err)
		}
		return jobNames(sc)
	}

	names := full(&stubReflector{})
	for _, old := range handedOverJobs {
		if names[old] != 0 {
			t.Errorf("%s is still registered", old)
		}
	}
	for _, kept := range []string{"saturday-status-snapshot", weeklyAIConceptReviewJobName, operatorTickJob} {
		if names[kept] != 1 {
			t.Errorf("%s registered %d times, want 1", kept, names[kept])
		}
	}
	if n := full(nil)["saturday-status-snapshot"]; n != 0 {
		t.Errorf("without a reflector the snapshot is registered %d times, want 0", n)
	}

	checkOldJobSources(t)
	checkOldJobDocs(t)
}

// oldRunners may only be called by the operator missions and by the three
// methods kept for existing tests; those methods have no caller at all.
var (
	oldRunners = []string{"runReflection", "runConsolidation", "runKnowledgeConsolidation", "runPlaybookPromoter"}
	oldMethods = []string{"saturdayReflection", "saturdayConsolidation", "sundayKnowledgeConsolidation"}
)

// oldJobUses reports every use of the old code outside those places.
func oldJobUses(t *testing.T, sources map[string]string) []string {
	t.Helper()
	var problems []string
	for path, src := range sources {
		file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		missions := filepath.Base(path) == "operator_missions.go"
		for _, decl := range file.Decls {
			node, kept := ast.Node(decl), false
			if fn, ok := decl.(*ast.FuncDecl); ok {
				if fn.Body == nil {
					continue
				}
				node, kept = fn.Body, fn.Recv != nil && slices.Contains(oldMethods, fn.Name.Name)
			}
			ast.Inspect(node, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.SelectorExpr:
					if slices.Contains(oldMethods, v.Sel.Name) {
						problems = append(problems, path+" refers to "+v.Sel.Name)
					}
				case *ast.Ident:
					if slices.Contains(oldRunners, v.Name) && !missions && !kept {
						problems = append(problems, path+" uses "+v.Name)
					}
				}
				return true
			})
		}
	}
	return problems
}

func checkOldJobSources(t *testing.T) {
	t.Helper()
	sources := map[string]string{}
	for _, dir := range []string{".", "../../cmd/server"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no source files in %s: %v", dir, err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(filepath.Clean(path))
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			sources[path] = string(raw)
		}
	}
	if problems := oldJobUses(t, sources); len(problems) != 0 {
		t.Errorf("the old jobs are still reachable: %v", problems)
	}

	// The control: a registration under another name must be reported.
	const anchor = "func (sc *Scheduler) registerSaturdayJobs(s gocron.Scheduler) error {\n"
	src := sources["scheduler.go"]
	bad := strings.Replace(src, anchor, anchor+"\t_ = gocron.NewTask(sc.saturdayReflection)\n", 1)
	if bad == src {
		t.Fatal("replacement did not apply -- test is stale")
	}
	sources["scheduler.go"] = bad
	if problems := oldJobUses(t, sources); len(problems) == 0 {
		t.Error("control: a second registration of saturdayReflection is not reported")
	} else {
		t.Logf("control: reported %v", problems)
	}
}

// jobTableProblems reads the job table of the architecture document.
func jobTableProblems(doc string) []string {
	_, section, found := strings.Cut(doc, "\n## Scheduler jobs\n")
	if !found {
		return []string{"no Scheduler jobs section"}
	}
	section, _, _ = strings.Cut(section, "\n## ")
	rows := map[string]int{}
	for _, line := range strings.Split(section, "\n") {
		if name, ok := strings.CutPrefix(line, "| `"); ok {
			name, _, _ = strings.Cut(name, "`")
			rows[name]++
		}
	}
	var problems []string
	for _, old := range handedOverJobs {
		if rows[old] != 0 {
			problems = append(problems, "the table still lists "+old)
		}
	}
	if rows[operatorTickJob] != 1 {
		problems = append(problems, "the table must list "+operatorTickJob+" once")
	}
	return problems
}

func checkOldJobDocs(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile("../../docs/architecture.md")
	if err != nil {
		t.Fatalf("read architecture.md: %v", err)
	}
	doc := string(raw)
	if problems := jobTableProblems(doc); len(problems) != 0 {
		t.Errorf("docs/architecture.md: %v", problems)
	}
	const anchor = "| `" + operatorTickJob + "` |"
	bad := strings.Replace(doc, anchor, "| `saturday-reflection` | Weekly | old |\n"+anchor, 1)
	if bad == doc {
		t.Fatal("replacement did not apply -- the table has no operator-tick row")
	}
	if problems := jobTableProblems(bad); len(problems) == 0 {
		t.Error("control: an old name in the table is not reported")
	} else {
		t.Logf("control: reported %v", problems)
	}
}

// [F1224-604] The tick runs right after Start and then every minute, each time
// with at most 30 seconds.
func TestScheduler_OperatorTick_EveryMinute(t *testing.T) {
	sc, err := New(&stubLearningStore{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	left := make(chan time.Duration, 1)
	if err := sc.WithOperatorTick(func(ctx context.Context) {
		var d time.Duration
		if at, ok := ctx.Deadline(); ok {
			d = time.Until(at)
		}
		select {
		case left <- d:
		default:
		}
	}); err != nil {
		t.Fatalf("WithOperatorTick: %v", err)
	}
	sc.Start()
	defer sc.Stop()
	select {
	case d := <-left:
		if d <= 0 || d > 30*time.Second {
			t.Errorf("time left of a tick = %v, want (0, 30s]", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no tick within 5s of Start")
	}

	i := slices.IndexFunc(sc.s.Jobs(), func(j gocron.Job) bool { return j.Name() == operatorTickJob })
	if i < 0 {
		t.Fatal("no operator-tick job")
	}
	next, err := sc.s.Jobs()[i].NextRuns(2)
	if err != nil || len(next) != 2 {
		t.Fatalf("NextRuns = %v, %v", next, err)
	}
	if gap := next[1].Sub(next[0]); gap != time.Minute {
		t.Errorf("runs are %v apart, want 1m", gap)
	}
}
