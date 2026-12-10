package memories_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/KucherenkoIvan/go-kernel/ddd"
	"github.com/KucherenkoIvan/go-kernel/ddd/dddtest"
	"github.com/KucherenkoIvan/go-kernel/events"

	sqliteadapter "github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/adapters/sqlite"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/ports"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/usecases/managememories"
	"github.com/KucherenkoIvan/go-agent-memory/internal/shared/infra/storage"
)

type usageRow struct {
	Op, Face, Client, KeyName, IDs, KeywordsAll, KeywordsAny, Query, Source string
	Offset                                                                  int
	Total                                                                   sql.NullInt64
}

func usageRows(t *testing.T, store *storage.Store) []usageRow {
	t.Helper()
	rows, err := store.DB.DB().QueryContext(context.Background(), `
		SELECT op, face, client, key_name, memory_ids, keywords_all, keywords_any, query, "offset", total, source
		FROM usage_events ORDER BY pk`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close() //nolint:errcheck // test cursor
	var out []usageRow
	for rows.Next() {
		var r usageRow
		if err := rows.Scan(&r.Op, &r.Face, &r.Client, &r.KeyName, &r.IDs,
			&r.KeywordsAll, &r.KeywordsAny, &r.Query, &r.Offset, &r.Total, &r.Source); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func ids(values ...string) string {
	out := "["
	for i, v := range values {
		if i > 0 {
			out += ","
		}
		out += `"` + v + `"`
	}
	return out + "]"
}

// Every successful call leaves one row naming the op, the caller, and the
// memories it touched — pack included, which access_count never sees.
func TestUsage_EverySuccessfulCallIsRecorded(t *testing.T) {
	local, store := setupLocal(t)
	ctx := context.Background()
	svc := local.As(ports.Caller{Face: ports.FaceMCP, Client: "claude-code"})

	first := mustStore(t, svc, managememories.StoreInput{
		Content: "first", Summary: "first", Keywords: []string{"go"}, Source: "  claude-opus-5-5 ",
	})
	// no source: the use-case defaults it to the harness (mustStore would
	// fill one in)
	second, err := svc.Store(ctx, managememories.StoreInput{
		Content: "second", Summary: "second", Keywords: []string{"go"}, TTLHours: 24, Supersedes: string(first),
	})
	if err != nil {
		t.Fatal(err)
	}
	steps := []func() error{
		func() error {
			_, err := svc.Search(ctx, ports.SearchFilters{KeywordsAny: []string{"GO"}, Query: "second"})
			return err
		},
		func() error {
			_, err := svc.Search(ctx, ports.SearchFilters{Keywords: []string{"go"}, Offset: 3, SkipTotal: true})
			return err
		},
		func() error { _, err := svc.Get(ctx, second); return err },
		func() error { _, err := svc.Recall(ctx, []string{"go"}, "", 0); return err },
		func() error { return svc.Rate(ctx, second, true) },
		func() error { return svc.Rate(ctx, second, false) },
		func() error { return svc.Delete(ctx, second) },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	if err := local.Close(ctx); err != nil { // flush the read queue
		t.Fatal(err)
	}

	got := usageRows(t, store)
	// reads land through the queue, so order by kind: writes in call order,
	// reads in call order
	want := []struct{ op, ids string }{
		{ports.OpStore, ids(string(first))},
		{ports.OpSupersede, ids(string(second), string(first))},
		{ports.OpRateUp, ids(string(second))},
		{ports.OpRateDown, ids(string(second))},
		{ports.OpDelete, ids(string(second))},
		{ports.OpSearch, ids(string(second))},
		{ports.OpSearch, "[]"},
		{ports.OpGet, ids(string(second))},
		{ports.OpPack, ids(string(second))},
	}
	byOp := map[string][]usageRow{}
	for _, r := range got {
		if r.Face != ports.FaceMCP || r.Client != "claude-code" {
			t.Errorf("%s: caller %s/%s", r.Op, r.Face, r.Client)
		}
		byOp[r.Op] = append(byOp[r.Op], r)
	}
	if len(got) != len(want) {
		t.Fatalf("%d usage rows, want %d: %+v", len(got), len(want), got)
	}
	seen := map[string]int{}
	for _, w := range want {
		rows := byOp[w.op]
		i := seen[w.op]
		seen[w.op]++
		if i >= len(rows) || rows[i].IDs != w.ids {
			t.Errorf("%s #%d: got %+v, want ids %s", w.op, i, rows, w.ids)
		}
	}

	if byOp[ports.OpStore][0].Source != "claude-opus-5-5" {
		t.Errorf("store records the source as persisted (trimmed): %q", byOp[ports.OpStore][0].Source)
	}
	if byOp[ports.OpSupersede][0].Source != "claude-code" {
		t.Errorf("a store without source defaults to the harness: %q", byOp[ports.OpSupersede][0].Source)
	}
	anySearch, allSearch := byOp[ports.OpSearch][0], byOp[ports.OpSearch][1]
	if anySearch.KeywordsAny != "go" || anySearch.KeywordsAll != "" || anySearch.Query != "second" ||
		!anySearch.Total.Valid || anySearch.Total.Int64 != 1 {
		t.Errorf("search row must carry normalized any-keywords, query and total: %+v", anySearch)
	}
	if allSearch.KeywordsAll != "go" || allSearch.Offset != 3 || allSearch.Total.Valid {
		t.Errorf("all-keywords, offset, and no total when skipped: %+v", allSearch)
	}
	if byOp[ports.OpPack][0].KeywordsAny != "go" || byOp[ports.OpPack][0].Total.Valid {
		t.Errorf("pack row: %+v", byOp[ports.OpPack][0])
	}
}

func TestUsage_FailuresLeaveNoRow(t *testing.T) {
	local, store := setupLocal(t)
	svc := local.As(ports.Caller{Face: ports.FaceCLI})
	ctx := context.Background()

	if _, err := svc.Get(ctx, "missing"); err == nil {
		t.Fatal("get of a missing id must fail")
	}
	if err := svc.Rate(ctx, "missing", true); err == nil {
		t.Fatal("rate of a missing id must fail")
	}
	if err := svc.Delete(ctx, "missing"); err == nil {
		t.Fatal("delete of a missing id must fail")
	}
	if _, err := svc.Store(ctx, managememories.StoreInput{Content: "x", Summary: "x", TTLHours: 1}); err == nil {
		t.Fatal("store without keywords must fail")
	}
	if _, err := svc.Store(ctx, managememories.StoreInput{
		Content: "x", Summary: "x", Keywords: []string{"k"}, TTLHours: 1, Supersedes: "missing",
	}); err == nil {
		t.Fatal("superseding a missing id must fail")
	}
	if err := local.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if rows := usageRows(t, store); len(rows) != 0 {
		t.Fatalf("failed calls were recorded: %+v", rows)
	}
}

// The TUI searches per keystroke; its deliberate actions still count.
func TestUsage_TUISearchesAreNotRecorded(t *testing.T) {
	local, store := setupLocal(t)
	ctx := context.Background()
	id := mustStore(t, local.As(testCaller), managememories.StoreInput{Content: "c", Summary: "s", Keywords: []string{"k"}})

	tui := local.As(ports.Caller{Face: ports.FaceTUI})
	if _, err := tui.Search(ctx, ports.SearchFilters{KeywordsAny: []string{"k"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := tui.Recall(ctx, []string{"k"}, "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := tui.Get(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := local.Close(ctx); err != nil {
		t.Fatal(err)
	}

	rows := usageRows(t, store)
	if len(rows) != 2 || rows[0].Op != ports.OpStore || rows[1].Op != ports.OpGet || rows[1].Face != ports.FaceTUI {
		t.Fatalf("want the store and the tui get only: %+v", rows)
	}
}

// failingUsage refuses every in-transaction write and counts enqueued reads.
type failingUsage struct{ enqueued int }

var errUsageDown = errors.New("usage table unavailable")

func (f *failingUsage) Record(context.Context, ddd.Transaction, ports.UsageEvent) error {
	return errUsageDown
}

func (f *failingUsage) Enqueue(ports.UsageEvent) { f.enqueued++ }

// A write and its usage row are one transaction: if the row cannot be
// written, neither is the memory. Reads never see the recorder's health.
func TestUsage_WriteRollsBackWithItsRow_ReadsDoNotCare(t *testing.T) {
	_, store := setupLocal(t)
	ctx := context.Background()
	pub := events.NewChannelPublisher()
	t.Cleanup(func() { _ = pub.Close(context.Background()) })
	repo := sqliteadapter.NewMemoryRepository(store.DB)
	reader := sqliteadapter.NewMemoryReader(store.DB)
	usage := &failingUsage{}

	storeCmd := managememories.NewStoreCommand(store.DB, ddd.UUIDv7Generator{}, ddd.SystemClock{}, repo, pub, usage)
	_, err := storeCmd.Execute(ctx, testCaller, managememories.StoreInput{
		Content: "c", Summary: "s", Keywords: []string{"k"}, TTLHours: 1,
	})
	if !errors.Is(err, errUsageDown) {
		t.Fatalf("store must fail with the usage error, got %v", err)
	}
	search := managememories.NewSearchQuery(reader, usage)
	page, err := search.Execute(ctx, testCaller, ports.SearchFilters{KeywordsAny: []string{"k"}})
	if err != nil {
		t.Fatalf("a read must not depend on the recorder: %v", err)
	}
	if len(page.Results) != 0 {
		t.Fatalf("the failed store must have rolled back: %+v", page.Results)
	}
	if usage.enqueued != 1 {
		t.Fatalf("the search must still be enqueued once, got %d", usage.enqueued)
	}
}

// Close drains what is queued, then turns later reads into no-ops instead
// of panics on a closed queue.
func TestUsageRecorder_CloseDrainsThenIgnores(t *testing.T) {
	_, store := setupLocal(t)
	ctx := context.Background()
	recorder := sqliteadapter.NewUsageRecorder(store.DB, ddd.SystemClock{})

	for range 300 {
		recorder.Enqueue(ports.UsageEvent{Op: ports.OpGet, Caller: testCaller, MemoryIDs: []string{"m"}})
	}
	if err := recorder.Close(ctx); err != nil {
		t.Fatal(err)
	}
	recorder.Enqueue(ports.UsageEvent{Op: ports.OpGet, Caller: testCaller})
	if err := recorder.Close(ctx); err != nil {
		t.Fatal("Close must be idempotent:", err)
	}
	if rows := usageRows(t, store); len(rows) != 300 {
		t.Fatalf("all 300 queued events must land before Close returns, got %d", len(rows))
	}
}

// The schema refuses an op or face outside the documented lists — a
// typo'd constant fails on its first write, not in a report months later.
func TestUsageSchema_RejectsUnknownOpAndFace(t *testing.T) {
	_, store := setupLocal(t)
	ctx := context.Background()
	recorder := sqliteadapter.NewUsageRecorder(store.DB, ddd.SystemClock{})
	t.Cleanup(func() { _ = recorder.Close(ctx) })

	for _, event := range []ports.UsageEvent{
		{Op: "fetch", Caller: testCaller},
		{Op: ports.OpGet, Caller: ports.Caller{Face: "robot"}},
	} {
		if err := recorder.Record(ctx, ddd.NoTransaction, event); err == nil {
			t.Errorf("schema accepted %+v", event)
		}
	}
}

// A read never waits on the log: with the writer starved of its connection
// (:memory: pools exactly one, held here), Enqueue past the queue's
// capacity still returns, and Close honors its deadline instead of waiting.
func TestUsageRecorder_FullQueueDropsAndCloseHonorsDeadline(t *testing.T) {
	_, store := setupLocal(t)
	ctx := context.Background()
	recorder := sqliteadapter.NewUsageRecorder(store.DB, ddd.SystemClock{})

	err := store.DB.WithinTx(ctx, func(ddd.Transaction) error {
		returned := make(chan struct{})
		go func() {
			for range 2000 {
				recorder.Enqueue(ports.UsageEvent{Op: ports.OpGet, Caller: testCaller})
			}
			close(returned)
		}()
		select {
		case <-returned:
		case <-time.After(5 * time.Second):
			t.Fatal("Enqueue blocked on a full queue")
		}

		short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		if err := recorder.Close(short); err == nil {
			t.Error("Close must report the deadline while the writer is starved")
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("Close ignored its deadline: %v", elapsed)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := recorder.Close(ctx); err != nil { // connection free again: drains
		t.Fatal(err)
	}
	rows := usageRows(t, store)
	if len(rows) == 0 || len(rows) >= 2000 {
		t.Fatalf("want the queued rows written and the overflow dropped, got %d", len(rows))
	}
}

// Rows carry the injected clock's time, in the fixed-width layout that
// keeps `at` sortable as text.
func TestUsageRecorder_StampsTheInjectedClockFixedWidth(t *testing.T) {
	_, store := setupLocal(t)
	ctx := context.Background()
	at := time.Date(2026, 3, 4, 5, 6, 7, 100_000_000, time.FixedZone("x", 3*3600))
	recorder := sqliteadapter.NewUsageRecorder(store.DB, dddtest.FixedClock{Time: at})
	t.Cleanup(func() { _ = recorder.Close(ctx) })

	if err := recorder.Record(ctx, ddd.NoTransaction, ports.UsageEvent{Op: ports.OpGet, Caller: testCaller}); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := store.DB.DB().QueryRowContext(ctx, `SELECT at FROM usage_events`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "2026-03-04T02:06:07.100000Z" {
		t.Fatalf("at = %q: want UTC, microseconds, trailing zeros kept", got)
	}
}
