// Package memories is the feature: the Memory aggregate, its use-cases, and
// the Service facade every face (MCP, CLI, TUI) is built on. The facade has
// a local implementation today and a gRPC-client one in the hosted phase —
// faces never know which they got.
package memories

import (
	"context"

	"github.com/KucherenkoIvan/go-kernel/ddd"
	"github.com/KucherenkoIvan/go-kernel/events"
	kernelsqlite "github.com/KucherenkoIvan/go-kernel/sqlite"

	sqliteadapter "github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/adapters/sqlite"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/ports"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/usecases/managememories"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/domain"
)

// Service is the application facade the faces depend on.
type Service interface {
	Store(ctx context.Context, in managememories.StoreInput) (domain.MemoryID, error)
	Search(ctx context.Context, filters ports.SearchFilters) (domain.SearchPage, error)
	Get(ctx context.Context, id domain.MemoryID) (*domain.MemoryReadModel, error)
	Rate(ctx context.Context, id domain.MemoryID, up bool) error
	// Recall assembles the top-ranked memories for the keywords (any may
	// match; more matches rank higher) into one context block. text
	// optionally narrows with a full-text query on top.
	Recall(ctx context.Context, keywords []string, text string, budgetChars int) (string, error)
	// Delete hard-prunes a memory — no undo. For knowledge that should not
	// exist at all; when the topic survives and only the knowledge changed,
	// the correction supersedes instead.
	Delete(ctx context.Context, id domain.MemoryID) error
}

// Backend is what a connection hands a face: nothing is callable until the
// face says who is calling. Every Service call is attributed to that
// caller in the usage log, so forgetting to scope is a compile error, not
// a silently anonymous row. Faces scope once they know the caller — per
// process for the CLI, per connection for the TUI, per request for MCP and
// the gRPC server.
type Backend interface {
	As(caller ports.Caller) Service
}

// Local is the in-process Backend over one database file.
type Local struct {
	usage *sqliteadapter.UsageRecorder
	uc    *useCases
}

type useCases struct {
	store  *managememories.StoreCommand
	rate   *managememories.RateCommand
	delete *managememories.DeleteCommand
	search *managememories.SearchQuery
	get    *managememories.GetQuery
	recall *managememories.RecallQuery
}

// New wires the local Backend: port → adapter, then use-cases. Close it to
// flush queued usage events.
func New(db *kernelsqlite.Client, pub *events.ChannelPublisher) *Local {
	var repo ports.MemoryRepository = sqliteadapter.NewMemoryRepository(db)
	var reader ports.MemoryReader = sqliteadapter.NewMemoryReader(db)
	var producer ports.MemoryEventProducer = pub
	usage := sqliteadapter.NewUsageRecorder(db, ddd.SystemClock{})
	var txManager ddd.TxManager = db

	return &Local{usage: usage, uc: &useCases{
		store:  managememories.NewStoreCommand(txManager, ddd.UUIDv7Generator{}, ddd.SystemClock{}, repo, producer, usage),
		rate:   managememories.NewRateCommand(txManager, repo, producer, usage),
		delete: managememories.NewDeleteCommand(txManager, repo, producer, usage),
		search: managememories.NewSearchQuery(reader, usage),
		get:    managememories.NewGetQuery(reader, usage),
		recall: managememories.NewRecallQuery(reader, usage),
	}}
}

func (l *Local) As(caller ports.Caller) Service {
	return &localService{caller: caller, uc: l.uc}
}

// Close drains the read-path usage queue (bounded by ctx). Call it before
// closing the database.
func (l *Local) Close(ctx context.Context) error {
	return l.usage.Close(ctx)
}

type localService struct {
	caller ports.Caller
	uc     *useCases
}

func (s *localService) Store(ctx context.Context, in managememories.StoreInput) (domain.MemoryID, error) {
	return s.uc.store.Execute(ctx, s.caller, in)
}

func (s *localService) Search(ctx context.Context, filters ports.SearchFilters) (domain.SearchPage, error) {
	return s.uc.search.Execute(ctx, s.caller, filters)
}

func (s *localService) Get(ctx context.Context, id domain.MemoryID) (*domain.MemoryReadModel, error) {
	return s.uc.get.Execute(ctx, s.caller, id)
}

func (s *localService) Rate(ctx context.Context, id domain.MemoryID, up bool) error {
	return s.uc.rate.Execute(ctx, s.caller, id, up)
}

func (s *localService) Recall(ctx context.Context, keywords []string, text string, budgetChars int) (string, error) {
	return s.uc.recall.Execute(ctx, s.caller, keywords, text, budgetChars)
}

func (s *localService) Delete(ctx context.Context, id domain.MemoryID) error {
	return s.uc.delete.Execute(ctx, s.caller, id)
}
