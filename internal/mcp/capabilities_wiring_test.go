package mcp

import (
	"context"
	"reflect"
	"sort"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v2/internal/snapshot"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
)

// wiringLLMEnvKeys repeats allLLMEnvKeys from capabilities_test.go, which is in
// package mcp_test and therefore not visible here.
var wiringLLMEnvKeys = []string{
	"AI_PROVIDER", "AI_FALLBACK_PROVIDERS",
	"CLAUDE_API_KEY",
	"OPENROUTER_API_KEY", "OPENROUTER_MODEL", "OPENROUTER_MODELS",
	"GROQ_API_KEY", "GROQ_MODEL",
	"OPENAI_COMPATIBLE_BASE_URL", "OPENAI_COMPATIBLE_MODEL", "OPENAI_COMPATIBLE_API_KEY",
}

// The snapshot fakes are never called: wiring only stores them.
type wiringSnapshotStore struct{ snapshot.StoreIface }

type wiringSnapshotGen struct{ snapshot.GeneratorIface }

// wiredFields maps each boolean of CapabilityReport to a check that the Server
// field behind it is really set.
var wiredFields = map[string]func(*Server) bool{
	"Classifier":           func(s *Server) bool { return s.classifier != nil },
	"DecisionDrafter":      func(s *Server) bool { return s.drafter != nil },
	"Snapshot":             func(s *Server) bool { return s.snapshotStore != nil && s.snapshotGen != nil },
	"CompletionCandidates": func(s *Server) bool { return s.completionCandidates != nil },
	"MergedPRsStore":       func(s *Server) bool { return s.mergedPRsStore != nil },
}

// inconsistentCapabilities returns, sorted, the rows where report does not say
// "wired" or s does not hold the matching collaborator.
func inconsistentCapabilities(s *Server, report CapabilityReport) []string {
	var bad []string
	value := reflect.ValueOf(report)
	for name, wired := range wiredFields {
		flag := value.FieldByName(name)
		if !flag.IsValid() || !flag.Bool() || !wired(s) {
			bad = append(bad, name)
		}
	}
	sort.Strings(bad)
	return bad
}

// [F1224-216] A capability reported as wired must have its Server field set,
// and every boolean of CapabilityReport must have a row in wiredFields.
func TestWireOptionalCapabilities_ReportMatchesServerFields(t *testing.T) {
	// Not parallel: uses t.Setenv.
	for _, k := range wiringLLMEnvKeys {
		t.Setenv(k, "")
	}
	t.Setenv("CLAUDE_API_KEY", "test-key-for-capability-wiring")

	stores, err := storage.NewServerStores(context.Background(), storage.FactoryConfig{
		Backend:    storage.BackendSQLite,
		SQLitePath: NewMigratedSQLitePath(t, "capabilities_wiring.db"),
	})
	if err != nil {
		t.Fatalf("NewServerStores: %v", err)
	}
	t.Cleanup(func() { _ = stores.Close() })

	s, err := New(stores)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	report := s.WireOptionalCapabilities(CapabilityInputs{
		Chain:          llm.BuildChainFromEnv(),
		SnapshotStore:  wiringSnapshotStore{},
		SnapshotGen:    wiringSnapshotGen{},
		CandidateStore: ResolveCandidateStore(stores),
		MergedPRsStore: ResolveMergedPRsStore(stores),
	})

	var boolFields, rows []string
	for _, f := range reflect.VisibleFields(reflect.TypeOf(report)) {
		if f.Type.Kind() == reflect.Bool {
			boolFields = append(boolFields, f.Name)
		}
	}
	for name := range wiredFields {
		rows = append(rows, name)
	}
	sort.Strings(boolFields)
	sort.Strings(rows)
	if !reflect.DeepEqual(boolFields, rows) {
		t.Fatalf("CapabilityReport booleans = %v, wiredFields rows = %v", boolFields, rows)
	}

	if bad := inconsistentCapabilities(s, report); len(bad) != 0 {
		t.Errorf("reported and held capabilities disagree for %v (report %+v)", bad, report)
	}

	// The same report against a Server nothing was wired into must fail every
	// row, or the field checks above prove nothing.
	unwired, err := New(stores)
	if err != nil {
		t.Fatalf("New (unwired): %v", err)
	}
	if bad := inconsistentCapabilities(unwired, report); !reflect.DeepEqual(bad, rows) {
		t.Errorf("unwired Server flagged %v, want every row %v", bad, rows)
	}
}
