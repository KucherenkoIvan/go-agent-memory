package ports

import (
	"context"
	"strings"
	"unicode"

	"github.com/KucherenkoIvan/go-kernel/ddd"
)

// Faces a call can arrive through. Recorded on every usage event, so
// analytics can tell an agent's MCP session from a shell-out or a human.
const (
	FaceMCP = "mcp"
	FaceCLI = "cli"
	FaceTUI = "tui"
)

// ParseFace accepts only the known faces — the gRPC server's check on what
// a client declares.
func ParseFace(raw string) (string, bool) {
	switch raw {
	case FaceMCP, FaceCLI, FaceTUI:
		return raw, true
	}
	return "", false
}

// Usage operations — UsageEvent.Op values. Migration 0006 CHECKs the same
// list; a new op needs both.
const (
	OpStore     = "store"
	OpSupersede = "supersede" // a store that corrects an existing memory
	OpDelete    = "delete"
	OpRateUp    = "rate_up"
	OpRateDown  = "rate_down"
	OpGet       = "get"
	OpSearch    = "search"
	OpPack      = "pack"
)

// Caller is who is on the other end of a Service call, as far as the faces
// can tell without asking the agent: the face it came through, the harness
// behind it, and — in hosted mode — the API key's name. None of it is
// agent-typed free text; that is what makes it countable.
type Caller struct {
	// Face is FaceMCP, FaceCLI or FaceTUI; "" only for a hosted-mode client
	// too old to declare one.
	Face string
	// Client is the normalized harness name (see NormalizeClient): the MCP
	// handshake's clientInfo.name, RECALL_CLIENT, or "" when unknown.
	Client string
	// KeyName is the API key's name in hosted mode, pinned by the server
	// from authentication; empty locally.
	KeyName string
}

// IsAgent reports whether this caller's searches are retrieval worth a
// usage event: an agent face. The TUI searches per keystroke and probes the
// backend with searches — typing, not retrieval — and a face-less legacy
// client could be either, so neither records searches or packs.
func (c Caller) IsAgent() bool {
	return c.Face == FaceMCP || c.Face == FaceCLI
}

// DefaultSource is a stored memory's source when the writer names none:
// the harness when known, else the face.
func (c Caller) DefaultSource() string {
	if c.Client != "" {
		return c.Client
	}
	return c.Face
}

const (
	maxClientLength   = 64
	maxClientRawBytes = 256 // bounds the work on a hostile hosted-mode header
)

// NormalizeClient canonicalizes a harness name: lowercase; whitespace and
// underscore runs become one dash; anything but ASCII letters, digits and
// -./ is dropped; no leading or trailing dash; at most 64 bytes.
// "Claude Code", "claude_code" and "claude-code" count as one client.
func NormalizeClient(raw string) string {
	if len(raw) > maxClientRawBytes {
		raw = raw[:maxClientRawBytes]
	}
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(raw) {
		switch {
		case unicode.IsSpace(r) || r == '_' || r == '-':
			dash = b.Len() > 0
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '/'):
			if dash {
				b.WriteByte('-')
				dash = false
			}
			b.WriteRune(r)
		}
		if b.Len() >= maxClientLength {
			break
		}
	}
	return strings.TrimRight(b.String()[:min(b.Len(), maxClientLength)], "-")
}

// UsageEvent is one successful Service call, for product analytics: what
// was asked, what came back, through which face.
type UsageEvent struct {
	Op     string
	Caller Caller
	// MemoryIDs touched: the memory read, rated, stored or deleted; for
	// supersede the new memory then the old; for search and pack the
	// returned ids in rank order, starting at rank Offset+1.
	MemoryIDs []string
	// KeywordsAll and KeywordsAny are search/pack's normalized keyword
	// filters (every one required / any one matches).
	KeywordsAll []string
	KeywordsAny []string
	Query       string // search/pack: full-text query
	Offset      int    // search: rows skipped before MemoryIDs[0]
	Total       *int   // search: exact match count; nil when not counted
	// Source is the stored memory's source as persisted (store/supersede
	// only): the writer's free text, the caller's default when it gave
	// none, or the key name in hosted mode.
	Source string
}

// UsageRecorder appends usage events.
type UsageRecorder interface {
	// Record writes inside tx: the event commits or rolls back with the
	// write it describes. For store, supersede, rate and delete.
	Record(ctx context.Context, tx ddd.Transaction, event UsageEvent) error
	// Enqueue hands a read-path event to a background writer and returns at
	// once — never an error, never a wait on the write lock another process
	// may hold. A full queue drops the event: analytics never slows a read.
	Enqueue(event UsageEvent)
}
