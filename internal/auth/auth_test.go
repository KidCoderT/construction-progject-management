package auth

import (
	"strings"
	"testing"
)

func TestPasswords(t *testing.T) {
	hash, err := HashPassword("CorrectHorseBatteryStaple42!")
	if err != nil || !strings.HasPrefix(hash, "$argon2id$") {
		t.Fatalf("hash: %q %v", hash, err)
	}
	if ok, rehash := VerifyPassword(hash, "CorrectHorseBatteryStaple42!"); !ok || rehash {
		t.Fatalf("argon2id verify: ok=%v rehash=%v", ok, rehash)
	}
	if ok, _ := VerifyPassword(hash, "CorrectHorseBatteryStaple43!"); ok {
		t.Fatal("wrong password accepted")
	}
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("short password accepted")
	}

	// Hashes produced by @better-auth/utils 0.4.2 (the old Node server).
	// The second password is full-width with a ligature, so it only matches after NFKC.
	legacy := []struct{ hash, password string }{
		{"09e3b82fcfc1e3ee94702c8b4d1c4236:62cbae7cd131c14de95d8c35d211da40d9dfb36112d0d3e7a0e8bf389da00256d71a06f7f223b15a8eac692db1af8c31f4123f2fc8fe69027c8cdee468aaf64d", "CorrectHorseBatteryStaple42!"},
		{"2b0aec9af7dbf78ae3782773bb30b779:3dbb0dd8ccf0118f735270389e61405c437b35eb6f3660d8fda492116a0d878e261946b38139b21b7c9b33150b8b5cc55551340a2d5050709634987cd74f2cf1", "Ｐａｓｓｗｏｒｄ-ﬁ-12345"},
	}
	for _, c := range legacy {
		if ok, rehash := VerifyPassword(c.hash, c.password); !ok || !rehash {
			t.Fatalf("legacy verify %q: ok=%v rehash=%v", c.password, ok, rehash)
		}
		if ok, _ := VerifyPassword(c.hash, c.password+"x"); ok {
			t.Fatal("legacy: wrong password accepted")
		}
	}
	if ok, _ := VerifyPassword("garbage", "anything-long-enough"); ok {
		t.Fatal("malformed hash accepted")
	}
}

func TestTokensAndLimiter(t *testing.T) {
	token := NewToken()
	if !ValidToken(token) || ValidToken(token[1:]) || ValidToken(strings.Repeat("!", 43)) {
		t.Fatal("token validation")
	}
	if HashToken(token) == HashToken(NewToken()) {
		t.Fatal("tokens collide")
	}
	l := NewLimiter(2, 60e9)
	if !l.Allow("a") || !l.Allow("a") || l.Allow("a") || !l.Allow("b") {
		t.Fatal("limiter")
	}
}
