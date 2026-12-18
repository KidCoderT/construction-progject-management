package db

import "testing"

func TestRebind(t *testing.T) {
	for query, want := range map[string]string{
		`SELECT ? , ?`: `SELECT $1 , $2`,
		`SELECT '?', ? WHERE role IN ('owner', 'manager') AND x = ?`: `SELECT '?', $1 WHERE role IN ('owner', 'manager') AND x = $2`,
		`SELECT 'it''s ?', ?`: `SELECT 'it''s ?', $1`,
	} {
		if got := rebind(query, []any{1}); got != want {
			t.Errorf("rebind(%q) = %q, want %q", query, got, want)
		}
	}
	if got := rebind(`-- can't ?`, nil); got != `-- can't ?` {
		t.Errorf("a query without arguments changed: %q", got)
	}
}
