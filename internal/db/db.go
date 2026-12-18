// Package db opens the PostgreSQL database and applies the embedded migrations.
//
// Queries are written with ? placeholders; DB and Tx rewrite them to $1..$n.
package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

//go:embed migrations/*.sql
var migrations embed.FS

// DB is a connection pool. Its query methods take ? placeholders.
type DB struct{ pool *sql.DB }

// Tx is a transaction whose query methods take ? placeholders.
type Tx struct{ *sql.Tx }

func Open(url string) (*DB, error) {
	pool, err := sql.Open("pgx", url)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(); err != nil {
		pool.Close()
		return nil, fmt.Errorf("open database: %w", err)
	}
	return &DB{pool: pool}, nil
}

func (d *DB) Close() error { return d.pool.Close() }

func (d *DB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return d.pool.ExecContext(ctx, rebind(query, args), args...)
}

func (d *DB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return d.pool.QueryContext(ctx, rebind(query, args), args...)
}

func (d *DB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return d.pool.QueryRowContext(ctx, rebind(query, args), args...)
}

func (t Tx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return t.Tx.ExecContext(ctx, rebind(query, args), args...)
}

func (t Tx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return t.Tx.QueryContext(ctx, rebind(query, args), args...)
}

func (t Tx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return t.Tx.QueryRowContext(ctx, rebind(query, args), args...)
}

// rebind turns each ? outside a single-quoted literal into $1, $2, ….
// A query without arguments is left alone (it may be a migration whose
// comments hold apostrophes).
func rebind(query string, args []any) string {
	if len(args) == 0 {
		return query
	}
	var b strings.Builder
	n, quoted := 0, false
	for _, r := range query {
		switch {
		case r == '\'':
			quoted = !quoted // '' toggles twice, so escaped quotes work
		case r == '?' && !quoted:
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// writeLock is the advisory lock every write transaction holds.
const writeLock = 7_311_202_401

// Tx runs fn in a write transaction and commits when fn returns nil.
func (d *DB) Tx(ctx context.Context, fn func(Tx) error) error {
	tx, err := d.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// ponytail: one write at a time for the whole app, as under SQLite. Read
	// committed, so each writer sees the one before it. Per-project locks
	// if writes ever queue.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, writeLock); err != nil {
		return err
	}
	if err := fn(Tx{tx}); err != nil {
		return err
	}
	return tx.Commit()
}

// Read runs fn in a read-only snapshot.
func (d *DB) Read(ctx context.Context, fn func(Tx) error) error {
	tx, err := d.pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(Tx{tx})
}

// Migrate applies every embedded migration that has not run yet, in order.
func (d *DB) Migrate(ctx context.Context) (applied []string, err error) {
	if _, err := d.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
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
		err = d.Tx(ctx, func(tx Tx) error {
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

// Size is the database's size in bytes.
func (d *DB) Size(ctx context.Context) (int64, error) {
	var n int64
	err := d.QueryRowContext(ctx, `SELECT pg_database_size(current_database())`).Scan(&n)
	return n, err
}

// Pending reports whether any embedded migration has not been applied.
func (d *DB) Pending(ctx context.Context) (bool, error) {
	names, _ := fs.Glob(migrations, "migrations/*.sql")
	var count int
	err := d.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&count)
	if err != nil {
		return true, nil // table missing: nothing applied yet
	}
	return count < len(names), nil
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
