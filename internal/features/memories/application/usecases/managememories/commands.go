// Package managememories holds the memories use-cases: store/rate commands
// and the search/get/recall queries.
package managememories

import (
	"context"
	"strings"

	"github.com/KucherenkoIvan/go-kernel/ddd"

	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/ports"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/domain"
)

// StoreInput carries everything a writer provides.
type StoreInput struct {
	Content  string
	Summary  string
	Keywords []string
	Source   string
	TTLHours int
	// Supersedes marks an existing memory as corrected by this one.
	Supersedes string
}

// StoreCommand — build the memory, persist it (and the superseded one)
// atomically, publish the facts.
type StoreCommand struct {
	txManager ddd.TxManager
	ids       ddd.IDGenerator
	clock     ddd.Clock
	repo      ports.MemoryRepository
	events    ports.MemoryEventProducer
	usage     ports.UsageRecorder
}

func NewStoreCommand(txManager ddd.TxManager, ids ddd.IDGenerator, clock ddd.Clock, repo ports.MemoryRepository, events ports.MemoryEventProducer, usage ports.UsageRecorder) *StoreCommand {
	return &StoreCommand{txManager: txManager, ids: ids, clock: clock, repo: repo, events: events, usage: usage}
}

func (c *StoreCommand) Execute(ctx context.Context, caller ports.Caller, in StoreInput) (domain.MemoryID, error) {
	// the agent's free text when given; otherwise the caller names itself,
	// so every face defaults the same way
	if strings.TrimSpace(in.Source) == "" {
		in.Source = caller.DefaultSource()
	}
	memory, err := domain.NewMemory(
		domain.MemoryID(c.ids.NewID()),
		in.Content, in.Summary, in.Keywords, in.Source, in.TTLHours,
		c.clock.Now().UTC(),
	)
	if err != nil {
		return "", err
	}

	err = c.txManager.WithinTx(ctx, func(tx ddd.Transaction) error {
		if in.Supersedes != "" {
			old, err := c.repo.GetByID(ctx, tx, domain.MemoryID(in.Supersedes))
			if err != nil {
				return err
			}
			if old == nil {
				return &domain.MemoryNotFoundError{}
			}
			if err := old.MarkSuperseded(memory.ID()); err != nil {
				return err
			}
			if err := c.repo.Save(ctx, tx, old); err != nil {
				return err
			}
			if err := c.events.Publish(ctx, tx, old.PopEvents()...); err != nil {
				return err
			}
		}
		if err := c.repo.Save(ctx, tx, memory); err != nil {
			return err
		}
		if err := c.events.Publish(ctx, tx, memory.PopEvents()...); err != nil {
			return err
		}
		event := ports.UsageEvent{Op: ports.OpStore, Caller: caller,
			MemoryIDs: []string{string(memory.ID())}, Source: memory.Snapshot().Source}
		if in.Supersedes != "" {
			event.Op = ports.OpSupersede
			event.MemoryIDs = append(event.MemoryIDs, in.Supersedes)
		}
		return c.usage.Record(ctx, tx, event)
	})
	if err != nil {
		return "", err
	}
	return memory.ID(), nil
}

// DeleteCommand — hard prune, the one destructive operation: for memories
// that should not exist at all, where superseding would only preserve
// noise. Dangling superseded_by references to a deleted id are accepted.
type DeleteCommand struct {
	txManager ddd.TxManager
	repo      ports.MemoryRepository
	events    ports.MemoryEventProducer
	usage     ports.UsageRecorder
}

func NewDeleteCommand(txManager ddd.TxManager, repo ports.MemoryRepository, events ports.MemoryEventProducer, usage ports.UsageRecorder) *DeleteCommand {
	return &DeleteCommand{txManager: txManager, repo: repo, events: events, usage: usage}
}

func (c *DeleteCommand) Execute(ctx context.Context, caller ports.Caller, id domain.MemoryID) error {
	return c.txManager.WithinTx(ctx, func(tx ddd.Transaction) error {
		memory, err := c.repo.GetByID(ctx, tx, id)
		if err != nil {
			return err
		}
		if memory == nil {
			return &domain.MemoryNotFoundError{}
		}
		if err := c.repo.Delete(ctx, tx, id); err != nil {
			return err
		}
		if err := c.events.Publish(ctx, tx, domain.NewMemoryDeletedEvent(domain.MemoryDeletedData{MemoryID: id})); err != nil {
			return err
		}
		return c.usage.Record(ctx, tx, ports.UsageEvent{Op: ports.OpDelete, Caller: caller, MemoryIDs: []string{string(id)}})
	})
}

// RateCommand — explicit usefulness feedback after an agent used a memory.
type RateCommand struct {
	txManager ddd.TxManager
	repo      ports.MemoryRepository
	events    ports.MemoryEventProducer
	usage     ports.UsageRecorder
}

func NewRateCommand(txManager ddd.TxManager, repo ports.MemoryRepository, events ports.MemoryEventProducer, usage ports.UsageRecorder) *RateCommand {
	return &RateCommand{txManager: txManager, repo: repo, events: events, usage: usage}
}

func (c *RateCommand) Execute(ctx context.Context, caller ports.Caller, id domain.MemoryID, up bool) error {
	return c.txManager.WithinTx(ctx, func(tx ddd.Transaction) error {
		memory, err := c.repo.GetByID(ctx, tx, id)
		if err != nil {
			return err
		}
		if memory == nil {
			return &domain.MemoryNotFoundError{}
		}
		if err := memory.Rate(up); err != nil {
			return err
		}
		if err := c.repo.Save(ctx, tx, memory); err != nil {
			return err
		}
		if err := c.events.Publish(ctx, tx, memory.PopEvents()...); err != nil {
			return err
		}
		op := ports.OpRateUp
		if !up {
			op = ports.OpRateDown
		}
		return c.usage.Record(ctx, tx, ports.UsageEvent{Op: op, Caller: caller, MemoryIDs: []string{string(id)}})
	})
}
