package grpcadapter_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	recallv1 "github.com/KucherenkoIvan/go-kernel/contracts/gen/grpc/recall/v1"
	"github.com/KucherenkoIvan/go-kernel/events"
	"github.com/KucherenkoIvan/go-kernel/grpckit"
	"github.com/KucherenkoIvan/go-kernel/grpckit/grpckittest"

	"github.com/KucherenkoIvan/go-agent-memory/internal/features/apikeys"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/apikeys/adapters/grpcauth"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories"
	grpcadapter "github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/adapters/grpc"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/ports"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/usecases/managememories"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/domain"
	"github.com/KucherenkoIvan/go-agent-memory/internal/shared/infra/storage"
)

// mapResolver backs each space with a real local service over :memory:.
type mapResolver struct {
	t      *testing.T
	spaces map[string]memories.Backend
	stores map[string]*storage.Store
	locals map[string]*memories.Local
}

func (r *mapResolver) ServiceFor(ctx context.Context, space string) (memories.Backend, error) {
	if svc, ok := r.spaces[space]; ok {
		return svc, nil
	}
	store, err := storage.Open(ctx, ":memory:")
	if err != nil {
		return nil, err
	}
	r.t.Cleanup(func() { _ = store.Close() })
	pub := events.NewChannelPublisher()
	r.t.Cleanup(func() { _ = pub.Close(context.Background()) })
	local := memories.New(store.DB, pub)
	r.t.Cleanup(func() { _ = local.Close(context.Background()) })
	r.spaces[space] = local
	r.stores[space] = store
	r.locals[space] = local
	return local, nil
}

// setup builds the full hosted stack in-process: real apikeys service, real
// auth interceptor, real handler over real per-space local services.
// setup dials services already scoped to a CLI caller — what every face
// hands its commands.
func setup(t *testing.T) (keys apikeys.Service, dial func(apiKey string) memories.Service) {
	t.Helper()
	keys, dialBackend, _ := setupWithResolver(t)
	return keys, func(apiKey string) memories.Service {
		return dialBackend(apiKey).As(ports.Caller{Face: ports.FaceCLI, Client: "test"})
	}
}

func setupWithResolver(t *testing.T) (keys apikeys.Service, dial func(apiKey string) *grpcadapter.Client, resolver *mapResolver) {
	t.Helper()

	keysStore, err := storage.OpenServer(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = keysStore.Close() })
	keys = apikeys.New(keysStore.DB)

	srv := grpckit.NewServer(
		grpckit.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		grpckit.WithUnaryInterceptor(grpcauth.UnaryInterceptor(keys)),
	)
	resolver = &mapResolver{t: t, spaces: map[string]memories.Backend{}, stores: map[string]*storage.Store{}, locals: map[string]*memories.Local{}}
	recallv1.RegisterMemoryServiceServer(srv, grpcadapter.NewHandler(resolver))
	conn := grpckittest.Serve(t, srv)

	return keys, func(apiKey string) *grpcadapter.Client {
		return grpcadapter.NewClient(conn, apiKey)
	}, resolver
}

func TestRemoteRoundtrip_SourceIsKeyName(t *testing.T) {
	keys, dial := setup(t)
	ctx := context.Background()

	created, err := keys.Create(ctx, "laptop-ivan", "team-x")
	if err != nil {
		t.Fatal(err)
	}
	client := dial(created.RawToken)

	// store claims source "cli" — the server must override with the key name
	id, err := client.Store(ctx, managememories.StoreInput{
		Content: "remote memories work end to end", Summary: "remote e2e",
		Keywords: []string{"e2e", "project:recall"}, Source: "cli", TTLHours: 30 * 24,
	})
	if err != nil {
		t.Fatal(err)
	}

	model, err := client.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if model.Source != "laptop-ivan" {
		t.Fatalf("source must be the key name, got %q", model.Source)
	}
	if model.Content != "remote memories work end to end" || len(model.Keywords) != 2 {
		t.Fatalf("model roundtrip: %+v", model)
	}

	// search with FTS + keyword filter through the wire
	results, err := searchResults(client, ctx, ports.SearchFilters{Query: "remote", Keywords: []string{"e2e"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].ID != string(id) || results[0].Snippet == "" {
		t.Fatalf("search: %+v", results)
	}

	// rate + recall + delete
	if err := client.Rate(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	pack, err := client.Recall(ctx, []string{"project:recall"}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pack, "remote e2e") {
		t.Fatalf("recall pack:\n%s", pack)
	}
	if err := client.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}

	// typed domain errors survive the wire
	var notFound *domain.MemoryNotFoundError
	if _, err := client.Get(ctx, id); !errors.As(err, &notFound) {
		t.Fatalf("not-found must map to the typed domain error, got: %v", err)
	}
}

func TestRemoteValidation_TypedErrorsAcrossTheWire(t *testing.T) {
	keys, dial := setup(t)
	ctx := context.Background()

	created, _ := keys.Create(ctx, "k", "space-a")
	client := dial(created.RawToken)

	var invalidTTL *domain.InvalidTTLError
	_, err := client.Store(ctx, managememories.StoreInput{
		Content: "x", Summary: "x", Keywords: []string{"k"}, // no ttl
	})
	if !errors.As(err, &invalidTTL) {
		t.Fatalf("invalid ttl: %v", err)
	}

	var noKeywords *domain.NoKeywordsError
	_, err = client.Store(ctx, managememories.StoreInput{
		Content: "x", Summary: "x", TTLHours: 24,
	})
	if !errors.As(err, &noKeywords) {
		t.Fatalf("no keywords: %v", err)
	}
}

func TestRemoteAuth_BadKeyIsFriendly(t *testing.T) {
	_, dial := setup(t)

	client := dial("rcl_" + strings.Repeat("0", 64))
	_, err := searchResults(client, context.Background(), ports.SearchFilters{})
	if err == nil || !strings.Contains(err.Error(), "recall remote status") {
		t.Fatalf("bad key error must point at remote status: %v", err)
	}
}

func TestSpaceIsolation_AtTheHandler(t *testing.T) {
	keys, dial := setup(t)
	ctx := context.Background()

	keyA, _ := keys.Create(ctx, "a", "space-a")
	keyB, _ := keys.Create(ctx, "b", "space-b")
	clientA, clientB := dial(keyA.RawToken), dial(keyB.RawToken)

	id, err := clientA.Store(ctx, managememories.StoreInput{
		Content: "secret of space a", Summary: "a's memory",
		Keywords: []string{"shared-keyword"}, TTLHours: 30 * 24,
	})
	if err != nil {
		t.Fatal(err)
	}

	results, err := searchResults(clientB, ctx, ports.SearchFilters{Keywords: []string{"shared-keyword"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 0 {
		t.Fatalf("space b sees space a's memories: %+v", results)
	}

	var notFound *domain.MemoryNotFoundError
	if _, err := clientB.Get(ctx, id); !errors.As(err, &notFound) {
		t.Fatalf("cross-space get must be not-found: %v", err)
	}
	if err := clientB.Delete(ctx, id); !errors.As(err, &notFound) {
		t.Fatalf("cross-space delete must be not-found: %v", err)
	}

	// a's memory is untouched
	if _, err := clientA.Get(ctx, id); err != nil {
		t.Fatalf("a's memory must survive b's attempts: %v", err)
	}
}

// searchResults unwraps the page — most assertions only care about rows.
func searchResults(svc memories.Service, ctx context.Context, f ports.SearchFilters) ([]domain.SearchResult, error) {
	page, err := svc.Search(ctx, f)
	return page.Results, err
}

// The caller crosses the wire as metadata: the server records the declared
// face and harness, pins the key name from auth, drops a face it does not
// know, and records searches only for agent faces.
func TestRemoteUsage_CallerCrossesTheWire(t *testing.T) {
	keys, dial, resolver := setupWithResolver(t)
	ctx := context.Background()

	created, err := keys.Create(ctx, "laptop-ivan", "team-x")
	if err != nil {
		t.Fatal(err)
	}
	backend := dial(created.RawToken)

	agent := backend.As(ports.Caller{Face: ports.FaceCLI, Client: "Claude Code", KeyName: "forged"})
	id, err := agent.Store(ctx, managememories.StoreInput{
		Content: "c", Summary: "s", Keywords: []string{"k"}, TTLHours: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Search(ctx, ports.SearchFilters{KeywordsAny: []string{"k"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Recall(ctx, []string{"k"}, "", 0); err != nil {
		t.Fatal(err)
	}
	// a human and a face-less (or unknown-face) client: their gets count,
	// their searches do not
	for _, caller := range []ports.Caller{{Face: ports.FaceTUI}, {Face: "robot", Client: "x"}, {}} {
		svc := backend.As(caller)
		if _, err := svc.Search(ctx, ports.SearchFilters{KeywordsAny: []string{"k"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Recall(ctx, []string{"k"}, "", 0); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Get(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := resolver.locals["team-x"].Close(ctx); err != nil { // flush the read queue
		t.Fatal(err)
	}

	rows, err := resolver.stores["team-x"].DB.DB().QueryContext(ctx,
		`SELECT op, face, client, key_name FROM usage_events ORDER BY pk`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close() //nolint:errcheck // test cursor
	var got []string
	for rows.Next() {
		var op, face, cl, key string
		if err := rows.Scan(&op, &face, &cl, &key); err != nil {
			t.Fatal(err)
		}
		got = append(got, op+"|"+face+"|"+cl+"|"+key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"store|cli|claude-code|laptop-ivan",
		"search|cli|claude-code|laptop-ivan",
		"pack|cli|claude-code|laptop-ivan",
		"get|tui||laptop-ivan",
		"get||x|laptop-ivan",
		"get|||laptop-ivan",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("usage rows:\n got %v\nwant %v", got, want)
	}
}
