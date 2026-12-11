// Package storage owns the memory database: default location, opening, and
// migrations.
//
// Multi-process access is the deployment model: a long-running MCP server
// and CLI one-shots (from any harness) share the same file. That is safe on
// one machine because the kernel's sqlite client sets WAL, busy_timeout, and
// BEGIN IMMEDIATE write transactions — see the kernel's sqlite guide. The
// file must live on a local filesystem, never NFS.
package storage

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/KucherenkoIvan/go-kernel/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// DefaultPath is the global memory location: cross-session knowledge is the
// point, so one file for everything unless overridden (RECALL_DB).
func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("storage: resolving home: %w", err)
	}
	return filepath.Join(home, ".local", "share", "recall", "memory.db"), nil
}

// Store is the opened database.
type Store struct {
	DB *sqlite.Client
}

// Open opens (creating if missing) the database and applies migrations.
// Concurrent recall processes are fine, starting together included: the
// kernel retries the open while another process switches a new file to WAL,
// and applies each migration once under the write lock.
func Open(ctx context.Context, path string) (*Store, error) {
	if err := ensureDir(path); err != nil {
		return nil, err
	}

	// read-path tuning on top of the kernel defaults. A file database has a
	// connection pool, so the pragmas go through WithPragma: every pooled
	// connection runs them, where an Exec after opening reaches one.
	// temp_store keeps sort/group spills in RAM; the cache ceiling (64MB)
	// matters for big stores and costs nothing for small ones.
	db, err := sqlite.OpenWith(path,
		sqlite.WithPragma("temp_store", "MEMORY"),
		sqlite.WithPragma("cache_size", "-65536"),
	)
	if err != nil {
		return nil, err
	}

	migrations, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("storage: embedded migrations: %w", err)
	}
	if err := db.Migrate(ctx, migrations); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Store{DB: db}, nil
}

// Close closes the database.
func (s *Store) Close() error {
	return s.DB.Close()
}

func ensureDir(path string) error {
	if strings.Contains(path, ":memory:") {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("storage: creating data dir: %w", err)
	}
	return nil
}
