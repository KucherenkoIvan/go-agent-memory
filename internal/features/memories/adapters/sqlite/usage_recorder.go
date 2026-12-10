package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/KucherenkoIvan/go-kernel/ddd"
	kernelsqlite "github.com/KucherenkoIvan/go-kernel/sqlite"

	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/ports"
)

// usageTimeLayout is fixed-width on purpose: RFC3339Nano trims trailing
// zeros, so ".1611Z" sorts after ".161198Z" as text. Analytics orders and
// buckets by `at` as a string; every value must have the same shape.
const usageTimeLayout = "2006-01-02T15:04:05.000000Z"

const (
	usageQueueSize = 1024
	usageBatchSize = 128
)

// UsageRecorder appends to usage_events. Write-path events go straight
// into the caller's transaction. Read-path events go through a queue to one
// background writer that batches them into short transactions — a context
// deadline does not interrupt SQLite's busy wait (measured: a 100ms
// deadline still waited out a 2s foreign write lock), so the only way a
// read never waits on another process's writer is to not write inline.
type UsageRecorder struct {
	db    *kernelsqlite.Client
	clock ddd.Clock

	mu     sync.RWMutex // guards closed against Enqueue racing Close
	closed bool
	queue  chan usageRow
	done   chan struct{}
}

// usageRow is an event stamped with its call time — stamped on the way in,
// so a queued read keeps the moment it happened, not the moment it landed.
type usageRow struct {
	at    string
	event ports.UsageEvent
}

// NewUsageRecorder starts the background writer; Close stops it.
func NewUsageRecorder(db *kernelsqlite.Client, clock ddd.Clock) *UsageRecorder {
	r := &UsageRecorder{
		db: db, clock: clock,
		queue: make(chan usageRow, usageQueueSize),
		done:  make(chan struct{}),
	}
	go r.drain()
	return r
}

func (r *UsageRecorder) Record(ctx context.Context, tx ddd.Transaction, event ports.UsageEvent) error {
	return insertUsage(ctx, r.db.Resolve(tx), r.stamp(event))
}

func (r *UsageRecorder) Enqueue(event ports.UsageEvent) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return
	}
	select {
	case r.queue <- r.stamp(event):
	default: // full: drop rather than block the read
	}
}

// Close stops accepting events and waits for the queue to drain, or for
// ctx — whichever comes first. Safe to call more than once.
func (r *UsageRecorder) Close(ctx context.Context) error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.queue)
	}
	r.mu.Unlock()
	select { // drained already wins over an expired ctx
	case <-r.done:
		return nil
	default:
	}
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("draining usage events: %w", ctx.Err())
	}
}

func (r *UsageRecorder) stamp(event ports.UsageEvent) usageRow {
	return usageRow{at: r.clock.Now().UTC().Format(usageTimeLayout), event: event}
}

// drain writes whatever is queued, a batch per transaction. A failed batch
// is dropped: there is nobody to report to on the read path (logs are
// discarded — stdout belongs to MCP), and retrying would only grow the
// backlog behind the same lock.
func (r *UsageRecorder) drain() {
	defer close(r.done)
	for first := range r.queue {
		batch := []usageRow{first}
	fill:
		for len(batch) < usageBatchSize {
			select {
			case row, ok := <-r.queue:
				if !ok {
					break fill
				}
				batch = append(batch, row)
			default:
				break fill
			}
		}
		_ = r.db.WithinTx(context.Background(), func(tx ddd.Transaction) error {
			for _, row := range batch {
				if err := insertUsage(context.Background(), r.db.Resolve(tx), row); err != nil {
					return err
				}
			}
			return nil
		})
	}
}

func insertUsage(ctx context.Context, q kernelsqlite.Querier, row usageRow) error {
	e := row.event
	ids := e.MemoryIDs
	if ids == nil {
		ids = []string{}
	}
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return fmt.Errorf("encoding usage memory ids: %w", err)
	}
	var total sql.NullInt64
	if e.Total != nil {
		total = sql.NullInt64{Int64: int64(*e.Total), Valid: true}
	}
	_, err = q.ExecContext(ctx, `
		INSERT INTO usage_events (at, op, face, client, key_name, memory_ids,
		                          keywords_all, keywords_any, query, "offset", total, source)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		row.at, e.Op, e.Caller.Face, e.Caller.Client, e.Caller.KeyName, string(idsJSON),
		strings.Join(e.KeywordsAll, " "), strings.Join(e.KeywordsAny, " "), e.Query,
		e.Offset, total, e.Source)
	if err != nil {
		return fmt.Errorf("recording usage: %w", err)
	}
	return nil
}
