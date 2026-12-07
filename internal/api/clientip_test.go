package api

import (
	"net/http/httptest"
	"testing"
)

func TestClientIP(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "100.64.0.7:5000"
	r.Header.Set("X-Real-IP", "203.0.113.9")
	r.Header.Set("X-Forwarded-For", "198.51.100.1")

	if got := (&server{}).clientIP(r); got != "100.64.0.7" {
		t.Errorf("no IPHeader: got %q, want the peer address", got)
	}
	if got := (&server{Options: Options{IPHeader: "X-Real-IP"}}).clientIP(r); got != "203.0.113.9" {
		t.Errorf("IPHeader set: got %q, want the header value", got)
	}
	r.Header.Del("X-Real-IP")
	if got := (&server{Options: Options{IPHeader: "X-Real-IP"}}).clientIP(r); got != "100.64.0.7" {
		t.Errorf("header missing: got %q, want the peer address", got)
	}
}
