package api_test

import (
	"net/http"
	"testing"
)

func TestHealth(t *testing.T) {
	h := newHarness(t)
	check := func(want int) {
		t.Helper()
		req, _ := http.NewRequest("GET", h.origin+"/health", nil)
		if got := h.send(req); got.status != want {
			t.Fatalf("GET /health = %d %v, want %d", got.status, got.body, want)
		}
	}
	check(200)
	h.db.Close()
	check(503)
}
