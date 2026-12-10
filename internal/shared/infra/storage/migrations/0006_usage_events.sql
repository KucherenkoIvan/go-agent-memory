-- Usage events: one row per successful Service call, for product analytics.
--
-- Why: the memories table keeps only running totals (votes, access_count,
-- last_accessed_at), so nothing could say when a memory was read, by whom,
-- or what search and pack returned — pack, the main read path, left no trace
-- at all. Append-only. Locally the table lives in your memory file; in
-- hosted mode the server records every client's calls (queries included)
-- in the space file, and `server spaces export` carries them along.
--
-- Columns that do not apply to an op stay empty ('' / '[]' / 0); total is
-- NULL unless the op is a search that counted its matches. TUI searches and
-- packs are not recorded (see ports.Caller.IsAgent).

CREATE TABLE usage_events (
  pk           integer PRIMARY KEY,
  at           text NOT NULL,               -- UTC, fixed width: 2006-01-02T15:04:05.000000Z
  op           text NOT NULL CHECK (op IN ('store','supersede','delete','rate_up','rate_down','get','search','pack')),
  face         text NOT NULL CHECK (face IN ('mcp','cli','tui','')), -- '' = hosted client too old to declare one
  client       text NOT NULL DEFAULT '',    -- normalized harness name ('' = unknown)
  key_name     text NOT NULL DEFAULT '',    -- hosted mode: the API key's name
  memory_ids   text NOT NULL DEFAULT '[]',  -- JSON array; search/pack: rank order from rank offset+1
  keywords_all text NOT NULL DEFAULT '',    -- search: every keyword required (normalized, space-separated)
  keywords_any text NOT NULL DEFAULT '',    -- search/pack: any keyword matches
  query        text NOT NULL DEFAULT '',    -- search/pack: full-text query
  "offset"     integer NOT NULL DEFAULT 0,  -- search: rows skipped (pagination)
  total        integer,                     -- search: exact match count
  source       text NOT NULL DEFAULT ''     -- store/supersede: the memory's source as persisted
);

CREATE INDEX usage_events_at_idx ON usage_events (at);
