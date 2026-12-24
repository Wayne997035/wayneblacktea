package trace_test

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/trace"
	migrationfs "github.com/Wayne997035/wayneblacktea/v2/migrations"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

var (
	pgOnce sync.Once
	pgPool *pgxpool.Pool
	pgErr  error
)

// startTracePostgres runs postgres:16-alpine and applies only 000092: the
// table has no FK and depends on no other table.
func startTracePostgres() (*pgxpool.Pool, error) {
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("wbt_trace"),
		tcpostgres.WithUsername("wbt"),
		tcpostgres.WithPassword("wbt"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		return nil, err
	}
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	// up, down, up: the down file has to undo the up file completely.
	for _, f := range []string{"000092_trace_spans.up.sql", "000092_trace_spans.down.sql", "000092_trace_spans.up.sql"} {
		body, err := migrationfs.FS.ReadFile(f)
		if err != nil {
			return nil, err
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			return nil, err
		}
	}
	return pool, nil
}

func openPostgresTraceStore(t *testing.T) *trace.Store {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	pgOnce.Do(func() { pgPool, pgErr = startTracePostgres() })
	if pgErr != nil {
		t.Fatalf("start postgres: %v", pgErr)
	}
	return trace.NewStore(pgPool)
}

type spanStore interface {
	InsertSpans(ctx context.Context, spans []trace.Span) error
	ListByRunID(ctx context.Context, runID uuid.UUID) ([]trace.Span, error)
}

// [F1223-41] [F1223-42] [F1223-46] The same spans, handed to both stores
// without Prepare, read back identical and clean.
func TestTraceStore_DualBackendParity(t *testing.T) {
	pg := openPostgresTraceStore(t)
	stores := map[string]spanStore{"sqlite": openSQLiteTraceStore(t), "postgres": pg}
	ctx := context.Background()
	runID := uuid.New()

	keyed := newSpan(runID, 0)
	keyed.Type = trace.SpanTrigger
	keyed.InputDigest = trace.DigestText("objective")
	keyed.OutputDigest = trace.DigestText("output")
	keyed.Summary = "trigger user_intent ref=" + fakeKey()
	keyed.Metadata = trace.Metadata{
		Status: fakeKey(), TriggerType: fakeKey(), TriggerRef: fakeKey(), PrincipalKind: fakeKey(),
		Provider: fakeKey(), Model: fakeKey(), FinishReason: fakeKey(), ErrorCode: fakeKey(),
		Turn: 1, InputTokens: 2, OutputTokens: 3, CostMicroUSD: 1 << 40,
		Capability: fakeKey(), // [F1224-231]
	}
	plain := newSpan(runID, 1) // empty metadata and digests
	dirty := newSpan(runID, 2)
	dirty.Summary = "a\x00b\xffc"
	dirty.Metadata.Model = "m\x00\xfe"

	raw := rawSpan(runID, 3) // [F1223-71]

	// Two writes on purpose: the key rows go first, so a store that skips
	// Prepare is caught reading a key back, not only by Postgres refusing NUL.
	read := map[string][]trace.Span{}
	for name, s := range stores {
		if err := s.InsertSpans(ctx, []trace.Span{keyed, plain, raw}); err != nil {
			t.Errorf("%s: insert key rows: %v", name, err)
		}
		if err := s.InsertSpans(ctx, []trace.Span{dirty}); err != nil {
			t.Errorf("%s: insert NUL row: %v", name, err)
		}
		got, err := s.ListByRunID(ctx, runID)
		if err != nil {
			t.Fatalf("%s: ListByRunID: %v", name, err)
		}
		read[name] = got
		assertCleanText(t, name, got)
		if len(got) != 4 {
			t.Errorf("%s: read %d spans, want 4", name, len(got))
		}
	}

	if !reflect.DeepEqual(read["sqlite"], read["postgres"]) {
		t.Errorf("backends differ:\n sqlite   %+v\n postgres %+v", read["sqlite"], read["postgres"])
	}
	if len(read["postgres"]) == 4 {
		want := keyed.StartedAt.Truncate(time.Millisecond)
		if got := read["postgres"][0]; !got.StartedAt.Equal(want) || got.ID != keyed.ID ||
			got.Metadata.CostMicroUSD != 1<<40 || got.Type != trace.SpanTrigger {
			t.Errorf("span 0 = %+v, want id %s started %s", got, keyed.ID, want)
		}
	}
}

// assertCleanText fails for any stored text holding the fake key, a NUL or
// invalid UTF-8.
func assertCleanText(t *testing.T, backend string, spans []trace.Span) {
	t.Helper()
	for _, sp := range spans {
		// [F1223-71] the digests and the type are text columns too.
		for _, v := range append(metaStrings(sp), sp.InputDigest, sp.OutputDigest, string(sp.Type)) {
			if strings.Contains(v, fakeKey()) {
				t.Errorf("%s: span %d read back the credential: %q", backend, sp.Sequence, v)
			}
			if strings.ContainsRune(v, 0) || !utf8.ValidString(v) {
				t.Errorf("%s: span %d field is not clean text: %q", backend, sp.Sequence, v)
			}
		}
	}
}

// [F1223-41] An empty slice writes nothing and one bad row writes none.
func TestTraceStore_InsertIsAllOrNothing(t *testing.T) {
	cases := []struct {
		name string
		open func(t *testing.T) spanStore
	}{
		{"sqlite", func(t *testing.T) spanStore { return openSQLiteTraceStore(t) }},
		{"postgres", func(t *testing.T) spanStore { return openPostgresTraceStore(t) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := tc.open(t)
			ctx := context.Background()
			runID := uuid.New()
			if err := store.InsertSpans(ctx, nil); err != nil {
				t.Fatalf("empty insert: %v", err)
			}
			a := newSpan(runID, 0)
			b := newSpan(runID, 1)
			b.ID = a.ID // primary key clash on the second row
			if err := store.InsertSpans(ctx, []trace.Span{a, b}); err == nil {
				t.Fatal("duplicate id: want an error")
			}
			got, err := store.ListByRunID(ctx, runID)
			if err != nil || len(got) != 0 {
				t.Fatalf("after a failed insert: %d rows, err=%v", len(got), err)
			}
		})
	}
}
