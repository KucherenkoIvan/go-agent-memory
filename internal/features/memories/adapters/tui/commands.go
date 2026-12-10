package tui

import (
	"context"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/ports"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/usecases/managememories"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/domain"
)

const debounceDelay = 100 * time.Millisecond

func debounceCmd(seq int) tea.Cmd {
	return tea.Tick(debounceDelay, func(time.Time) tea.Msg { return debounceMsg{seq: seq} })
}

// fetchMode tells the update loop what to do with arriving results.
type fetchMode int

const (
	fetchReplace fetchMode = iota // fresh query — swap the list
	fetchAppend                   // timeline page — extend the list
	fetchGrow                     // deeper layered search — re-merge, keep cursor
)

func searchCmd(ctx context.Context, svc memories.Service, seq int, spec searchSpec, fetch fetchMode) tea.Cmd {
	expected := spec.limit
	if expected <= 0 {
		expected = layerFetchLimit
		if spec.review {
			expected = widePoolLimit
		}
	}
	return func() tea.Msg {
		results, total, err := runSearch(ctx, svc, spec)
		if err != nil {
			return errMsg{op: "search", err: err}
		}
		return searchDoneMsg{seq: seq, results: results, fetch: fetch, expected: expected, total: total}
	}
}

func getCmd(ctx context.Context, svc memories.Service, id string, openForm bool) tea.Cmd {
	return func() tea.Msg {
		model, err := svc.Get(ctx, domain.MemoryID(id))
		if err != nil {
			return errMsg{op: "get", err: err}
		}
		return memoryLoadedMsg{model: model, openForm: openForm}
	}
}

func rateCmd(ctx context.Context, svc memories.Service, id string, up bool) tea.Cmd {
	return func() tea.Msg {
		if err := svc.Rate(ctx, domain.MemoryID(id), up); err != nil {
			return errMsg{op: "rate", err: err}
		}
		return ratedMsg{id: id, up: up}
	}
}

func deleteCmd(ctx context.Context, svc memories.Service, id string) tea.Cmd {
	return func() tea.Msg {
		if err := svc.Delete(ctx, domain.MemoryID(id)); err != nil {
			return errMsg{op: "delete", err: err}
		}
		return deletedMsg{id: id}
	}
}

func storeCmd(ctx context.Context, svc memories.Service, in managememories.StoreInput) tea.Cmd {
	return func() tea.Msg {
		id, err := svc.Store(ctx, in)
		if err != nil {
			return errMsg{op: "store", err: err}
		}
		return storedMsg{id: id}
	}
}

// reconnectProbeTimeout bounds the readiness check — a black-hole address
// must fail the reconnect, not hang it.
const reconnectProbeTimeout = 5 * time.Second

// reconnectCmd tears down the current service and rebuilds through the
// composition root's connect — which re-reads the remote config. grpc
// dialing is lazy (a bogus endpoint "connects" fine and only fails on the
// first RPC), so the new service is probed with a real request before the
// app is told it is connected.
func reconnectCmd(ctx context.Context, cleanup func(), connect scopedConnect) tea.Cmd {
	return func() tea.Msg {
		if cleanup != nil {
			cleanup()
		}
		svc, newCleanup, err := connect(ctx)
		if err != nil {
			return reconnectFailedMsg{err: err}
		}
		probeCtx, cancel := context.WithTimeout(ctx, reconnectProbeTimeout)
		defer cancel()
		if _, err := svc.Search(probeCtx, ports.SearchFilters{Limit: 1}); err != nil { //nolint:staticcheck // probe discards the page
			if newCleanup != nil {
				newCleanup()
			}
			return reconnectFailedMsg{err: err}
		}
		return reconnectedMsg{svc: svc, cleanup: newCleanup}
	}
}
