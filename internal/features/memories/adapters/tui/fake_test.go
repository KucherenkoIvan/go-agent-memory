package tui

import (
	"context"
	"slices"
	"time"

	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/ports"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/usecases/managememories"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/domain"
)

// fakeService is the hand-written test double for the facade: canned
// results, recorded calls, injectable errors.
type fakeService struct {
	callers  []ports.Caller
	searches []ports.SearchFilters
	rates    []struct {
		ID string
		Up bool
	}
	deletes []string
	stores  []managememories.StoreInput

	results   []domain.SearchResult
	memory    *domain.MemoryReadModel
	storeErr  error
	storeID   domain.MemoryID
	searchErr error
}

func (f *fakeService) Store(_ context.Context, in managememories.StoreInput) (domain.MemoryID, error) {
	f.stores = append(f.stores, in)
	if f.storeErr != nil {
		return "", f.storeErr
	}
	if f.storeID != "" {
		return f.storeID, nil
	}
	return "new-id", nil
}

// Search honors Order, Offset, Limit, and Total like the real reader — the
// TUI's pagination and sorting lean on those contract semantics.
func (f *fakeService) Search(_ context.Context, filters ports.SearchFilters) (domain.SearchPage, error) {
	f.searches = append(f.searches, filters)
	if f.searchErr != nil {
		return domain.SearchPage{}, f.searchErr
	}
	results := slices.Clone(f.results)
	rating := func(r domain.SearchResult) int { return r.VotesUp - r.VotesDown }
	switch filters.Order {
	case ports.OrderCreatedAsc:
		slices.SortStableFunc(results, func(a, b domain.SearchResult) int { return a.CreatedAt.Compare(b.CreatedAt) })
	case ports.OrderCreatedDesc:
		slices.SortStableFunc(results, func(a, b domain.SearchResult) int { return b.CreatedAt.Compare(a.CreatedAt) })
	case ports.OrderRatingAsc:
		slices.SortStableFunc(results, func(a, b domain.SearchResult) int { return rating(a) - rating(b) })
	case ports.OrderRatingDesc:
		slices.SortStableFunc(results, func(a, b domain.SearchResult) int { return rating(b) - rating(a) })
	case ports.OrderReadsAsc:
		slices.SortStableFunc(results, func(a, b domain.SearchResult) int { return a.AccessCount - b.AccessCount })
	case ports.OrderReadsDesc:
		slices.SortStableFunc(results, func(a, b domain.SearchResult) int { return b.AccessCount - a.AccessCount })
	}
	total := len(results)
	if filters.Offset > 0 {
		if filters.Offset >= len(results) {
			return domain.SearchPage{Total: total}, nil
		}
		results = results[filters.Offset:]
	}
	if filters.Limit > 0 && len(results) > filters.Limit {
		results = results[:filters.Limit]
	}
	return domain.SearchPage{Results: results, Total: total}, nil
}

func (f *fakeService) Get(_ context.Context, id domain.MemoryID) (*domain.MemoryReadModel, error) {
	if f.memory != nil && f.memory.ID == string(id) {
		return f.memory, nil
	}
	return nil, &domain.MemoryNotFoundError{}
}

func (f *fakeService) Rate(_ context.Context, id domain.MemoryID, up bool) error {
	f.rates = append(f.rates, struct {
		ID string
		Up bool
	}{string(id), up})
	return nil
}

func (f *fakeService) Recall(context.Context, []string, string, int) (string, error) { return "", nil }

func (f *fakeService) Delete(_ context.Context, id domain.MemoryID) error {
	f.deletes = append(f.deletes, string(id))
	return nil
}

func someResult(id, summary string) domain.SearchResult {
	return domain.SearchResult{
		ID: id, Summary: summary, Keywords: []string{"k"}, Source: "test", CreatedAt: time.Now(),
	}
}

// As records the caller a face scoped the facade to; the fake stays itself.
func (f *fakeService) As(caller ports.Caller) memories.Service {
	f.callers = append(f.callers, caller)
	return f
}
