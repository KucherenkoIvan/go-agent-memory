# go-agent-memory — Design

A harness-agnostic memory system for AI agents: research results, preferences, decisions, and locations stored in SQLite, findable by keyword, full-text search, and date — ranked by how useful past agents found them — so a fresh agent discovers what earlier agents learned, regardless of which model or harness either ran on.

Local-first: the memory **is one `.db` file**, no daemon required. Optionally hosted: the same core behind a gRPC server with API keys, accessed by the same CLI/TUI/MCP faces. Working name: repo `go-agent-memory`, binary **`recall`**.

## Faces

- **MCP server** (`recall run`, stdio, the default face) — the flagship adapter: one config line in any MCP-capable harness.
- **CLI** (`recall memory store|search|get|rate|delete|pack ...`) — for harnesses that shell out: one-shot commands, stable JSON output, exit codes, no prompts. Search/pack keywords are positional and OR-match; `--text` layers FTS on top.
- **TUI** (`recall run -t`) — the human face: browse, search, read, correct, prune.
- **Server** (`recall run -s`) — gRPC hosting for shared/team memory, administered via `recall server keys|spaces`; see Remote mode.

All faces sit on a small **application facade** with two implementations: *local* (in-process use-cases over the file) and *remote* (gRPC client) — so `--remote host:port --api-key ...` makes the same CLI/TUI/MCP talk to a hosted memory. This facade exists from day one even though remote ships later.

## Domain

**`Memory`** — the only aggregate:

| Field | Notes |
|---|---|
| content | markdown, non-empty |
| **summary** | one line; what search results show — agents scan summaries cheaply, then `get` the full body |
| keywords | normalized, unlimited; the only classification axis. Conventions live here (`project:go-kernel`, `task:lint`, `kind:decision`) — **there is no tree** (see below) |
| source | free-form writer identity — agents are asked for their model; defaults to the harness, else the face. Server mode derives it from the API key. Not countable: the canonical harness lives on usage events (see Usage analytics) |
| **ttl (hours, required)** | every memory expires — the writer picks the lifetime, there is no "never" (max 10 years). Expired memories drop out of default search like superseded ones; physical pruning is a later policy. *History: ttl was optional (0 = forever) through phase 3; agents defaulted their way past it and the store filled with facts nobody had bounded* |
| rating signals | up/down votes (explicit feedback via `rate`) + access count / last-accessed (implicit) |
| supersede link | agents never edit — a correction **supersedes** (new memory pointing at the old, which leaves default search) |

**Two ways knowledge leaves.** *Supersede* when the topic still exists and what we know about it changed — the old memory keeps its history and drops out of default search. *Delete* when it should never have existed or describes something gone entirely: a hard prune, no undo. Delete is available to every face including agents; the earlier TUI-only stance assumed agents could not judge obsolescence, but the alternative was that nobody did — expiry alone never removes the wrong memories, only the old ones.

**No `kind` column.** Cut once the store was a few hundred memories deep: it was required on every write, closed to six values, and read by nothing that ranks — absent from the score, it could only narrow a search nobody narrowed. Every classification it carried survives as a `kind:*` keyword (migration 0005 folds them in), where it is free-form, multi-valued, and full-text searchable like everything else. Human faces still offer the conventional tags as a browsing filter; nothing validates them.

**No `Node` tree.** Cut on cold-start grounds: a hierarchy nobody has populated is a hierarchy nobody will query, and everything a `project/task/topic` node would say is already a keyword. Conventional keyword prefixes give hierarchy-like scoping for free and require no ceremony from agents. If real grouping needs emerge, they materialize as *views over keywords*, not schema.

Events (`MemoryStored/Superseded/Rated`) remain for in-process reactions (TUI refresh, stats, future policies). They are not the analytics trail — reads never raise them, and nothing persists them.

## Usage analytics

The memory row keeps running totals only (votes, access count, last access), and `pack` — the main read path — never bumps them. Measuring the product needs the calls themselves, so every successful Service call from an agent appends one row to **`usage_events`** (migration 0006): `at`, `op` (store · supersede · delete · rate_up · rate_down · get · search · pack), the caller, the memory ids touched (search and pack: the returned ids in rank order, from rank `offset`+1 — pack records what it actually emitted), the keyword filters (all/any kept apart), the full-text query, search's exact total, and for stores the memory's `source` as persisted. "Successful" is per Service call: a `get_memory` batch whose third id is missing records the first two.

**The caller is never agent-typed.** A face gets a `memories.Backend`, which offers only `As(ports.Caller)`; the `Service` it returns is the only thing with methods, so an unscoped call does not compile. The caller is a face (`mcp` · `cli` · `tui`) plus a normalized harness name: MCP reads it from the handshake (`clientInfo.name`), the CLI from `RECALL_CLIENT` or Claude Code's `CLAUDECODE=1` marker (named `claude-code`, as its MCP handshake is — the marker is inherited, so a harness launched from a Claude Code shell counts as claude-code unless it sets `RECALL_CLIENT`), and the gRPC client forwards both as metadata (`recall-face`, `recall-client`) — envelope, not payload, so outside the proto contract; the server re-validates the face, re-normalizes the client, and pins the key name from auth. A typed value, not a context value: use-cases never read context. The store default for `source` (the harness, else the face) lives in the store use-case, once for every face.

**Searches and packs are recorded only for agent faces** (`mcp`, `cli`). The TUI searches per keystroke and probes the backend with searches — typing, not retrieval — so its searches are not recorded while its gets, rates, stores and deletes are. A hosted client too old to declare a face, and `recall remote` probes (which declare none on purpose), likewise record no searches. In hosted mode the face is the client's claim: a key holder can declare `tui` to keep searches out of the log.

**Writes record in their transaction; reads never wait for the log.** Store, supersede, rate and delete insert their row inside the write transaction — the event commits or rolls back with the write. Get, search and pack hand their row to an in-process queue; one background writer batches it into short transactions, and `Local.Close` drains it at shutdown (the CLI bounds that drain at 2s). A context deadline does not interrupt SQLite's busy wait — measured: a 100ms deadline still waited out a 2s foreign write lock — so writing inline would make every read wait on any other process's writer. A full queue drops events rather than block. Timestamps are stamped at call time, fixed-width microseconds, so `at` sorts as text.

**Where the rows live.** Locally the table is in your memory file and nothing leaves the machine. In hosted mode the server records every client's calls — queries included — in the space file, visible to anyone with that file or its export. In hosted mode a store's `source` is the key name, as on the memory; the agent's own text is not carried. No retention policy yet: rows are small (a full pack row is ~2KB of ids); prune by hand with `DELETE FROM usage_events WHERE at < ?`.

## Ranking

Search order = weighted blend, computed in SQL, tunable constants in one place:

```
score = bm25(FTS match) ⊕ rating (upvotes − downvotes, damped) ⊕ recency ⊕ access count (log-damped) ⊕ keyword matches (recall: keywords OR-filter, each match boosts)
```

Explicit feedback dominates implicit: a memory that agents *said* helped outranks one that merely got fetched. Downvoted-into-the-ground memories surface in a TUI "review candidates" view rather than being auto-deleted. No ML, no embeddings in MVP — sqlite-vec behind the same reader port later if FTS proves insufficient.

## Agent flows (the product, really)

**Discover:** `search` with task keywords → ranked list of *summaries* + snippets + ids (cheap to scan) → `get` the few that matter → after using one, `rate` it. For cold starts: `search` with no query returns the recent timeline.

**Recall pack:** `pack(keywords, budget)` — the one-call version: assembles the top-ranked memories into a single markdown block trimmed to a size budget, ready to drop into context. This is the tool agents will actually reach for at session start.

**Store:** finish work → `store` with content, one-line summary, keywords, ttl. **Search-before-store is the convention** (avoid near-duplicates); updating existing knowledge = `store --supersedes <id>`.

**Teach the agents:** `recall prompt` prints a recommended instructions block (when to search, how to store, keyword conventions, rating etiquette) for pasting into a harness's AGENTS.md/CLAUDE.md — the system documents its own usage contract.

## Storage decisions

- **FTS5 via SQL triggers, not a projector** — the file is multi-process (MCP server + CLI one-shots), and in-process events can't index another process's writes. Consistency mechanics live in the storage layer when storage is shared.
- **Multi-process local SQLite is the deployment model** — a harness-connected MCP server and CLI one-shots (any harness, any subagent) run concurrently against the global file. Safe because the kernel's sqlite client sets WAL + busy_timeout + `BEGIN IMMEDIATE` write transactions (kernel ≥ v0.11.1; immediate transactions eliminate the deferred-upgrade race, which silently *loses updates*, not just errors). Processes that start at the same moment are safe from kernel v0.21.0: it retries the open while another process switches a new file to WAL, and applies each migration once under the write lock. Same machine only — never NFS.
  *History: v2 of this design used a flock to enforce single-process instead; reversed once `recall run` (MCP) living in a harness config made the lock hold for entire sessions, blocking every CLI call meanwhile.*
- Implicit access-count updates are fire-and-forget single-statement writes (no transactions on the read path). Read-path usage events are not written inline at all: they go through a queue to one background writer (see Usage analytics).

## Remote mode (phase 3 — shipped)

`recall run -s` hosts shared memory over gRPC via the kernel (`grpckit` + `app.Run` + gRPC health + reflection). The contract lives in **go-kernel's `contracts/`** tree (`grpc/recall/v1`); recall imports the generated package.

**Tenancy: named spaces, N API keys per space.** A key (hashed at rest, `rcl_`-prefixed, checked by a `grpckit.WithUnaryInterceptor`) both authenticates and selects its space; the key's name becomes `source`, so shared memory attributes writers automatically. Revoking one teammate's key never rotates the others.

**One SQLite file per space** (`<server-dir>/spaces/<name>.db`, names locked to `[a-z0-9-]+`): isolation by construction — no space column, no WHERE-clause to forget — and every space file is byte-identical to a local `memory.db`. Migrate-to-local is `recall spaces export` (live-safe `VACUUM INTO`) + `RECALL_DB=<file>`; migrate-to-hosted is copying a local file in. A lazy `SpaceRegistry` opens spaces on first use; `keys.db` (own migration set) is the control plane.

**Client side:** `recall remote set <addr> <key>` (verified before saving; config at `~/.config/recall/remote.json`, 0600; `RECALL_REMOTE_ADDR`/`RECALL_API_KEY` override per-field) swaps the local Backend for the gRPC client inside `connect()` — every face (CLI, MCP, TUI) follows automatically, and typed domain errors survive the wire. Transport is plaintext: private network or TLS-terminating proxy.

## Surfaces (sketch)

MCP tools / CLI subcommands (1:1): `store_memory(content, summary, keywords[], ttl_hours, supersedes?, source)` · `search_memory(query?, keywords[]?, since?/until?, limit, all?)` · `get_memory(ids[])` · `rate_memory(ids[], up|down)` · `delete_memory(id)` · `pack(keywords[], budget)` · plus CLI-only `recall prompt`, `recall run [-m|-s|-t]`, and the `recall server keys|spaces` admin block.

## MVP → later

**Context cost is a design constraint.** The MCP face is measured, not guessed: tool schemas and instructions are paid once per session, every response is paid per call, and a model is the only consumer. So tools answer in plain text (the SDK's structured output would ship every payload twice), search returns only what decides "fetch this?" — id, summary, keywords, snippet — while get returns the rest, policy lives once in the instructions block instead of being restated in six tool descriptions, and get/rate take batches. Measured at the change: ~9.4 KB of session preamble and 5.8 KB per five-result search before; roughly a third of that after.

**MVP (local):** `Memory` aggregate with summary/ttl/rating fields · FTS5 ranked search with all filters · supersede · `store/search/get/rate/recall` over MCP + CLI · `recall prompt`. **Proof of done:** an agent stores research via MCP; a different harness finds it via CLI, ranked sensibly.
**Phase 2:** TUI (browse, review-candidates view, human edits) · stats/timeline.
**Phase 3:** hosted mode (`run -s`, API keys, remote facade for all faces).
**Later:** retention/dedup policies · `SummarizerGateway` consolidation (optional LLM, never required) · export/import · sqlite-vec.
**Non-goals:** vector DB ambitions, harness-specific integrations beyond MCP + CLI, *background* auto-deletion — pruning is always somebody's explicit call, agent or human, never a policy running behind their back.

## Open questions

1. **summary: required or optional?** Recommendation: **required** — it's cheap for the writer and it's what makes search results scannable; optional fields written by lazy agents stay empty.
2. Rating mechanics: are implicit access counts wanted at all, or explicit votes only? (Proposal: both, explicit-dominant.)
3. `recall` budget unit: characters (simple, model-agnostic) or approximate tokens? Proposal: characters.
4. Default DB location: global `~/.local/share/recall/memory.db` with `--db`/env override (proposal), or per-project files?
