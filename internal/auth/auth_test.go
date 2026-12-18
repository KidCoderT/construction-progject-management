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
