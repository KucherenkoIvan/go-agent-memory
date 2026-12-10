package server_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/ports"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/usecases/managememories"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/domain"
	"github.com/KucherenkoIvan/go-agent-memory/internal/server"
	"github.com/KucherenkoIvan/go-agent-memory/internal/shared/infra/storage"
)

func TestSpaceRegistry_IsolatesSpacesOnDisk(t *testing.T) {
	dir := t.TempDir()
	registry := server.NewSpaceRegistry(dir)
	ctx := context.Background()
	t.Cleanup(func() { _ = registry.Close(ctx) })

	backendA, err := registry.ServiceFor(ctx, "team-a")
	if err != nil {
		t.Fatal(err)
	}
	backendB, err := registry.ServiceFor(ctx, "team-b")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := backendA.As(ports.Caller{Face: ports.FaceCLI}).Store(ctx, managememories.StoreInput{
		Content: "a only", Summary: "s", Keywords: []string{"k"}, Source: "t", TTLHours: 30 * 24,
	}); err != nil {
		t.Fatal(err)
	}

	// two real files, and b sees nothing of a
	for _, name := range []string{"team-a.db", "team-b.db"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("space file %s: %v", name, err)
		}
	}
	results, err := searchResults(backendB.As(ports.Caller{Face: ports.FaceCLI}), ctx, ports.SearchFilters{})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 0 {
		t.Fatalf("space b must be empty: %+v", results)
	}
}

func TestSpaceRegistry_SameSpaceSameHandle(t *testing.T) {
	registry := server.NewSpaceRegistry(t.TempDir())
	ctx := context.Background()
	t.Cleanup(func() { _ = registry.Close(ctx) })

	const workers = 8
	services := make([]any, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc, err := registry.ServiceFor(ctx, "same")
			if err != nil {
				t.Error(err)
				return
			}
			services[i] = svc
		}()
	}
	wg.Wait()

	for i := 1; i < workers; i++ {
		if services[i] != services[0] {
			t.Fatal("concurrent first-open must converge on one handle")
		}
	}
}

func TestSpaceRegistry_RejectsUnsafeNames(t *testing.T) {
	registry := server.NewSpaceRegistry(t.TempDir())
	t.Cleanup(func() { _ = registry.Close(context.Background()) })

	for _, space := range []string{"../escape", "a/b", "", "UPPER"} {
		if _, err := registry.ServiceFor(context.Background(), space); err == nil {
			t.Errorf("space %q must be rejected", space)
		}
	}
}

// searchResults unwraps the page — most assertions only care about rows.
func searchResults(svc memories.Service, ctx context.Context, f ports.SearchFilters) ([]domain.SearchResult, error) {
	page, err := svc.Search(ctx, f)
	return page.Results, err
}

// Closing the registry flushes each space's queued read-path usage rows
// before the file closes — the shutdown path is what makes reads count.
func TestSpaceRegistry_CloseFlushesUsage(t *testing.T) {
	dir := t.TempDir()
	registry := server.NewSpaceRegistry(dir)
	ctx := context.Background()

	backend, err := registry.ServiceFor(ctx, "team-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.As(ports.Caller{Face: ports.FaceMCP}).Search(ctx, ports.SearchFilters{}); err != nil {
		t.Fatal(err)
	}
	if err := registry.Close(ctx); err != nil {
		t.Fatal(err)
	}

	store, err := storage.Open(ctx, filepath.Join(dir, "team-a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	var n int
	if err := store.DB.DB().QueryRowContext(ctx, `SELECT count(*) FROM usage_events WHERE op = 'search'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("the queued search must be on disk after Close, got %d rows", n)
	}
}
