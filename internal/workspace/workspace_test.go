//go:build integration

package workspace_test

import (
	"context"
	"os"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	"github.com/Wayne997035/wayneblacktea/v2/internal/workspace"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// strPtr returns a pointer to s, for building presence-aware
// workspace.UpsertRepoParams literals in this file's tests (Ω6).
func strPtr(s string) *string { return &s }

func setupPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set")
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatalf("parse DATABASE_URL: %v", err)
	}
	tlsCfg, err := storage.BuildTLSConfig(os.Getenv("APP_ENV"), os.Getenv("PGSSLROOTCERT"))
	if err != nil {
		t.Fatalf("build TLS config: %v", err)
	}
	if tlsCfg != nil {
		cfg.ConnConfig.TLSConfig = tlsCfg
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("failed to connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestUpsertAndGetRepo(t *testing.T) {
	pool := setupPool(t)
	wsID := uuid.New()
	store := workspace.NewStore(pool, &wsID)
	ctx := context.Background()

	repo, err := store.UpsertRepo(ctx, workspace.UpsertRepoParams{
		Name:     "test-repo-" + t.Name(),
		Language: strPtr("go"),
	})
	if err != nil {
		t.Fatalf("UpsertRepo: %v", err)
	}
	t.Cleanup(func() {
		_, cleanErr := pool.Exec(ctx, "DELETE FROM repos WHERE id = $1", repo.ID)
		if cleanErr != nil {
			t.Logf("cleanup repo: %v", cleanErr)
		}
	})

	got, err := store.RepoByName(ctx, repo.Name)
	if err != nil {
		t.Fatalf("RepoByName: %v", err)
	}
	if got.Name != repo.Name {
		t.Errorf("expected name=%s, got %s", repo.Name, got.Name)
	}
}

func TestRepoByName_NotFound(t *testing.T) {
	store := workspace.NewStore(setupPool(t), nil)
	ctx := context.Background()

	_, err := store.RepoByName(ctx, "nonexistent-repo-xyz")
	if err == nil {
		t.Fatal("expected ErrNotFound, got nil")
	}
}

func TestUpsertRepo_UpdateExisting(t *testing.T) {
	pool := setupPool(t)
	wsID := uuid.New()
	store := workspace.NewStore(pool, &wsID)
	ctx := context.Background()

	name := "test-upsert-update-" + t.Name()
	first, err := store.UpsertRepo(ctx, workspace.UpsertRepoParams{
		Name:     name,
		Language: strPtr("go"),
	})
	if err != nil {
		t.Fatalf("UpsertRepo first: %v", err)
	}
	t.Cleanup(func() {
		_, cleanErr := pool.Exec(ctx, "DELETE FROM repos WHERE id = $1", first.ID)
		if cleanErr != nil {
			t.Logf("cleanup repo: %v", cleanErr)
		}
	})

	second, err := store.UpsertRepo(ctx, workspace.UpsertRepoParams{
		Name:          name,
		Language:      strPtr("go"),
		CurrentBranch: strPtr("main"),
		Description:   strPtr("updated description"),
	})
	if err != nil {
		t.Fatalf("UpsertRepo second: %v", err)
	}

	if second.ID != first.ID {
		t.Errorf("upsert should return same ID: first=%s second=%s", first.ID, second.ID)
	}
	if !second.Description.Valid || second.Description.String != "updated description" {
		t.Errorf("expected updated description, got %+v", second.Description)
	}
}

func TestActiveRepos(t *testing.T) {
	store := workspace.NewStore(setupPool(t), nil)
	ctx := context.Background()

	repos, err := store.ActiveRepos(ctx)
	if err != nil {
		t.Fatalf("ActiveRepos: %v", err)
	}
	// Validate all returned repos have status=active (DB constraint guarantees it,
	// but verify the query filter is working correctly).
	for _, r := range repos {
		if r.Status != "active" {
			t.Errorf("expected status=active, got %s for repo %s", r.Status, r.Name)
		}
	}
}
