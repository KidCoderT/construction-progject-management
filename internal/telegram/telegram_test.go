package telegram

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAlertThrottle(t *testing.T) {
	s := &alertState{last: map[string]time.Time{}, held: map[string]int{}}
	now := time.Now()
	if _, ok := s.take("boom", now); !ok {
		t.Fatal("first alert must send")
	}
	for range 3 {
		if _, ok := s.take("boom", now.Add(time.Minute)); ok {
			t.Fatal("repeat inside the window must be muted")
		}
	}
	if _, ok := s.take("other", now); !ok {
		t.Fatal("a different message must send")
	}
	if note, ok := s.take("boom", now.Add(alertEvery)); !ok || note != " (+3 more since the last alert)" {
		t.Fatalf("after the window: %q %v", note, ok)
	}
}

func TestCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/botSECRET/") {
			t.Errorf("path %q", r.URL.Path)
		}
		w.Write([]byte(`{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`))
	}))
	defer srv.Close()
	err := (&Bot{Token: "SECRET", Base: srv.URL}).Send(context.Background(), 1, "hi")
	if !Blocked(err) {
		t.Fatalf("want blocked, got %v", err)
	}
	// A network error must not repeat the URL, which holds the token.
	err = (&Bot{Token: "SECRET", Base: "http://127.0.0.1:1"}).Send(context.Background(), 1, "hi")
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("error leaks the token or is nil: %v", err)
	}
}
