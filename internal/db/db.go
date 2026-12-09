// Package db opens the SQLite database and applies the embedded migrations.
//
// Nothing outside this package imports the driver, so moving to Postgres is
// a change here plus the SQL dialect (see docs/go-rewrite-plan.md §2).
package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

// DB holds a single writer connection and a pool of read-only connections.
// SQLite allows one writer at a time; funnelling writes through one connection
// with BEGIN IMMEDIATE avoids SQLITE_BUSY lock upgrades under load.
type DB struct {
	W *sql.DB
	R *sql.DB
}

// foreign_keys must be on for every connection: the composite-key cascades
// (task → subtasks, assignments, dependencies) depend on it.
const pragmas = "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"

func Open(path string) (*DB, error) {
	w, err := sql.Open("sqlite", path+"?"+pragmas+"&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	w.SetConnMaxIdleTime(0)
	if err := w.Ping(); err != nil {
		w.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	r, err := sql.Open("sqlite", path+"?"+pragmas+"&_pragma=query_only(1)")
	if err != nil {
		w.Close()
		return nil, err
	}
	r.SetMaxOpenConns(max(4, runtime.NumCPU()))
	return &DB{W: w, R: r}, nil
}

func (d *DB) Close() error {
	return errors.Join(d.R.Close(), d.W.Close())
}

// Tx runs fn in a write transaction and commits when fn returns nil.
func (d *DB) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := d.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Read runs fn in a read-only snapshot.
func (d *DB) Read(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := d.R.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(tx)
}

// Migrate applies every embedded migration that has not run yet, in order.
func (d *DB) Migrate(ctx context.Context) (applied []string, err error) {
	if _, err := d.W.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return nil, err
	}
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	for _, name := range names {
		base := strings.TrimPrefix(name, "migrations/")
		version, err := strconv.Atoi(strings.SplitN(base, "_", 2)[0])
		if err != nil {
			return applied, fmt.Errorf("migration %s: name must start with a number", base)
		}
		body, err := migrations.ReadFile(name)
		if err != nil {
			return applied, err
		}
		err = d.Tx(ctx, func(tx *sql.Tx) error {
			var exists int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations WHERE version = ?`, version).Scan(&exists); err != nil || exists > 0 {
				return err
			}
			if _, err := tx.ExecContext(ctx, string(body)); err != nil {
				return fmt.Errorf("migration %s: %w", base, err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, Now()); err != nil {
				return err
			}
			applied = append(applied, base)
			return nil
		})
		if err != nil {
			return applied, err
		}
	}
	return applied, nil
}

// Size is the database's size in bytes, counted in pages so it doesn't
// depend on whether the WAL has been checkpointed.
func (d *DB) Size(ctx context.Context) (int64, error) {
	var n int64
	err := d.R.QueryRowContext(ctx, `SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()`).Scan(&n)
	return n, err
}

// Pending reports whether any embedded migration has not been applied.
func (d *DB) Pending(ctx context.Context) (bool, error) {
	names, _ := fs.Glob(migrations, "migrations/*.sql")
	var count int
	err := d.R.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&count)
	if err != nil {
		return true, nil // table missing: nothing applied yet
	}
	return count < len(names), nil
}

// IsLegacy reports a database created by the old Node/Better Auth server.
func (d *DB) IsLegacy(ctx context.Context) bool {
	var n int
	d.R.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = '__drizzle_migrations'`).Scan(&n)
	return n > 0
}

const timeLayout = "2006-01-02T15:04:05Z"

// Now is the canonical timestamp format: RFC 3339, UTC, second precision.
// Fixed width, so text comparison orders correctly in SQL.
func Now() string { return Time(time.Now()) }

func Time(t time.Time) string { return t.UTC().Format(timeLayout) }

// NewID returns a random UUIDv4.
func NewID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
