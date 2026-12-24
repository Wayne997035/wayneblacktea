package runtime_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	migrationfs "github.com/Wayne997035/wayneblacktea/v2/migrations"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

type personaBackend struct {
	store func(ws *uuid.UUID) runtime.PersonaStore
	rows  func(t *testing.T, ws uuid.UUID) int
	// insertRaw writes one row past the store, with humor as given.
	insertRaw func(humor float64) error
}

const personaInsertColumns = `INSERT INTO interaction_profiles
    (workspace_id, directness, humor, verbosity, initiative, challenge_level, context_mode, updated_at)`

var (
	personaPgOnce sync.Once
	personaPgPool *pgxpool.Pool
	personaPgErr  error
)

func startPersonaPostgres() (*pgxpool.Pool, error) {
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("wbt_persona"),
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
	body, err := migrationfs.FS.ReadFile("000097_interaction_profiles.up.sql")
	if err != nil {
		return nil, err
	}
	_, err = pool.Exec(ctx, string(body))
	return pool, err
}

func openPersonaPostgres(t *testing.T) personaBackend {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	personaPgOnce.Do(func() { personaPgPool, personaPgErr = startPersonaPostgres() })
	if personaPgErr != nil {
		t.Fatalf("start postgres: %v", personaPgErr)
	}
	ctx := context.Background()
	return personaBackend{
		store: func(ws *uuid.UUID) runtime.PersonaStore { return runtime.NewPGPersonaStore(personaPgPool, ws) },
		rows: func(t *testing.T, ws uuid.UUID) int {
			t.Helper()
			var n int
			q := `SELECT COUNT(*) FROM interaction_profiles WHERE workspace_id = $1`
			if err := personaPgPool.QueryRow(ctx, q, ws).Scan(&n); err != nil {
				t.Fatalf("count: %v", err)
			}
			return n
		},
		insertRaw: func(humor float64) error {
			_, err := personaPgPool.Exec(ctx, personaInsertColumns+
				` VALUES ($1, 0.5, $2, 'adaptive', 0.5, 0.5, 'execution', NOW())`, uuid.New(), humor)
			return err
		},
	}
}

func openPersonaSQLite(t *testing.T) personaBackend {
	t.Helper()
	ctx := context.Background()
	d, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "persona.db"), "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return personaBackend{
		store: func(ws *uuid.UUID) runtime.PersonaStore { return sqlite.NewPersonaStore(d, ws) },
		rows: func(t *testing.T, ws uuid.UUID) int {
			t.Helper()
			var n int
			q := `SELECT COUNT(*) FROM interaction_profiles WHERE workspace_id = ?`
			if err := d.QueryRowContext(ctx, q, ws.String()).Scan(&n); err != nil {
				t.Fatalf("count: %v", err)
			}
			return n
		},
		insertRaw: func(humor float64) error {
			return d.ExecContext(ctx, personaInsertColumns+
				` VALUES (?, 0.5, ?, 'adaptive', 0.5, 0.5, 'execution', '2026-12-24T00:00:00.000Z')`,
				uuid.NewString(), humor)
		},
	}
}

var personaBackends = map[string]func(t *testing.T) personaBackend{
	"sqlite":   openPersonaSQLite,
	"postgres": openPersonaPostgres,
}

// [F1224-373] Both backends store, replace and refuse the same way.
func TestPersonaStore_DualBackendParity(t *testing.T) {
	for name, open := range personaBackends {
		t.Run(name, func(t *testing.T) { checkPersonaStore(t, open(t)) })
	}
}

func checkPersonaStore(t *testing.T, b personaBackend) {
	t.Helper()
	ctx := context.Background()
	ws := uuid.New()
	s := b.store(&ws)
	get := func(want runtime.PersonaSettings, step string) {
		t.Helper()
		got, err := s.GetPersona(ctx)
		if err != nil || got != want {
			t.Fatalf("%s: got %+v err=%v, want %+v", step, got, err, want)
		}
	}
	get(runtime.DefaultPersonaSettings(), "no row")

	first := runtime.PersonaSettings{Profile: runtime.InteractionProfile{
		Directness: 0.333, Humor: 1, Verbosity: "minimal", Initiative: 0, ChallengeLevel: 0.4,
	}, Mode: "incident"}
	second := runtime.PersonaSettings{Profile: runtime.InteractionProfile{
		Directness: 0, Humor: 0.99, Verbosity: "detailed", Initiative: 1, ChallengeLevel: 0.1,
	}, Mode: "exploration"}
	for _, want := range []runtime.PersonaSettings{first, second} {
		if err := s.UpsertPersona(ctx, want); err != nil {
			t.Fatalf("upsert: %v", err)
		}
		get(want, "read back")
	}
	if n := b.rows(t, ws); n != 1 {
		t.Errorf("rows = %d, want 1", n)
	}

	for name, breakIt := range map[string]func(*runtime.PersonaSettings){
		"humor":     func(p *runtime.PersonaSettings) { p.Profile.Humor = 1.5 },
		"verbosity": func(p *runtime.PersonaSettings) { p.Profile.Verbosity = "" },
		"mode":      func(p *runtime.PersonaSettings) { p.Mode = "panic" },
	} {
		bad := first
		breakIt(&bad)
		if err := s.UpsertPersona(ctx, bad); !errors.Is(err, runtime.ErrInvalidPersona) {
			t.Errorf("%s: err = %v, want ErrInvalidPersona", name, err)
		}
		get(second, name+" left the row alone")
	}

	other := uuid.New()
	if got, err := b.store(&other).GetPersona(ctx); err != nil || got != runtime.DefaultPersonaSettings() {
		t.Errorf("another workspace: %+v err=%v", got, err)
	}
	legacy := b.store(nil)
	if err := legacy.UpsertPersona(ctx, first); err != nil {
		t.Fatalf("nil workspace upsert: %v", err)
	}
	if n := b.rows(t, uuid.Nil); n != 1 {
		t.Errorf("nil workspace rows = %d, want 1 under uuid.Nil", n)
	}
	get(second, "nil workspace did not touch ws")

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.GetPersona(cancelled); err == nil {
		t.Error("cancelled read: err = nil")
	}
	if err := s.UpsertPersona(cancelled, first); err == nil {
		t.Error("cancelled write: err = nil")
	}
}

// [F1224-373] The tables refuse out-of-range values written past the store.
func TestInteractionProfilesMigration_RejectsOutOfRange(t *testing.T) {
	for name, open := range personaBackends {
		t.Run(name, func(t *testing.T) {
			b := open(t)
			if err := b.insertRaw(1); err != nil {
				t.Fatalf("control insert: %v", err)
			}
			for _, humor := range []float64{2, -0.1} {
				err := b.insertRaw(humor)
				if err == nil {
					t.Errorf("humor=%v was inserted", humor)
					continue
				}
				t.Logf("humor=%v refused: %v", humor, err)
			}
		})
	}
}
