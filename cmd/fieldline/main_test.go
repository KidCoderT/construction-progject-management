package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"net/url"
	"os"
	"testing"

	"fieldline/internal/db"
	"fieldline/internal/store"
)

func TestReceivesMail(t *testing.T) {
	notFound := &net.DNSError{Err: "no such host", IsNotFound: true}
	timeout := &net.DNSError{Err: "i/o timeout", IsTimeout: true}
	mx := func(recs []*net.MX, err error) func(context.Context, string) ([]*net.MX, error) {
		return func(context.Context, string) ([]*net.MX, error) { return recs, err }
	}
	host := func(addrs []string, err error) func(context.Context, string) ([]string, error) {
		return func(context.Context, string) ([]string, error) { return addrs, err }
	}
	for _, c := range []struct {
		name       string
		lookupMX   func(context.Context, string) ([]*net.MX, error)
		lookupHost func(context.Context, string) ([]string, error)
		want       bool
	}{
		{"good MX", mx([]*net.MX{{Host: "mx.example.com."}}, nil), host(nil, errors.New("not called")), true},
		{"null MX", mx([]*net.MX{{Host: "."}}, nil), host([]string{"192.0.2.1"}, nil), false},
		{"no MX, has address", mx(nil, notFound), host([]string{"192.0.2.1"}, nil), true},
		{"no records", mx(nil, notFound), host(nil, notFound), false},
		{"MX lookup timeout", mx(nil, timeout), host(nil, notFound), true},
		{"host lookup timeout", mx(nil, notFound), host(nil, timeout), true},
	} {
		if got := receivesMail(context.Background(), "example.com", c.lookupMX, c.lookupHost); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// testDB is a migrated database in a schema of its own, dropped afterwards.
func testDB(t *testing.T) *db.DB {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = "postgres://postgres@127.0.0.1:5432/fieldline_test?sslmode=disable"
	}
	admin, err := db.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 8)
	rand.Read(b)
	schema := "test_" + hex.EncodeToString(b)
	ctx := context.Background()
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.ExecContext(ctx, `DROP SCHEMA `+schema+` CASCADE`); admin.Close() })
	u, _ := url.Parse(base)
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	d, err := db.Open(u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return d
}

// TestWorkspacePayBounds: `workspace pay` refuses amounts and storage that
// aren't finite or are out of range, and records nothing.
func TestWorkspacePayBounds(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	st := store.New(d, t.TempDir(), "")
	if _, err := st.CreateUser(ctx, store.NewUser{Email: "c@example.test", Username: "client", Name: "Client", Password: "correct horse battery", Role: store.Member}); err != nil {
		t.Fatal(err)
	}
	w, err := st.CreateWorkspace(ctx, nil, "Acme", "client")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--amount", "1e20"}, {"--amount", "NaN"}, {"--amount", "-Inf"}, {"--amount", "100000000000.01"},
		{"--storage-gb", "NaN"}, {"--storage-gb", "1e9"},
	} {
		if err := workspacePay(ctx, st, w.ID, append([]string{"--slots", "1"}, args...)); err == nil {
			t.Errorf("%v was recorded", args)
		}
	}
	var n int
	d.QueryRowContext(ctx, `SELECT count(*) FROM payments WHERE workspace_id = ?`, w.ID).Scan(&n)
	if n != 0 {
		t.Errorf("%d payments recorded", n)
	}
	if err := workspacePay(ctx, st, w.ID, []string{"--slots", "1", "--amount", "-250.50"}); err != nil {
		t.Errorf("a refund within range: %v", err)
	}
}
