// Package auth holds the credential primitives: password hashing, opaque
// tokens and a small in-memory rate limiter. Sessions live in the store.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/scrypt"
	"golang.org/x/text/unicode/norm"
)

const (
	MinPasswordLen = 12
	MaxPasswordLen = 128
)

// argon2id parameters: OWASP's baseline (19 MiB, 2 passes, 1 lane).
const (
	argonMemory  = 19 * 1024
	argonTime    = 2
	argonThreads = 1
	argonKeyLen  = 32
)

var ErrPasswordLength = fmt.Errorf("Password must be between %d and %d characters", MinPasswordLen, MaxPasswordLen)

func ValidatePassword(password string) error {
	if n := utf8.RuneCountInString(password); n < MinPasswordLen || n > MaxPasswordLen {
		return ErrPasswordLength
	}
	return nil
}

// HashPassword returns a PHC-format argon2id hash.
func HashPassword(password string) (string, error) {
	if err := ValidatePassword(password); err != nil {
		return "", err
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// VerifyPassword checks a password against an argon2id hash or a legacy
// Better Auth scrypt hash. rehash is true when the caller should store a
// fresh argon2id hash (legacy format or outdated parameters).
func VerifyPassword(encoded, password string) (ok, rehash bool) {
	if strings.HasPrefix(encoded, "$argon2id$") {
		return verifyArgon(encoded, password)
	}
	return verifyBetterAuthScrypt(encoded, password), true
}

func verifyArgon(encoded, password string) (ok, rehash bool) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 {
		return false, false
	}
	var version int
	var memory, passes uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, false
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &passes, &threads); err != nil {
		return false, false
	}
	b64 := base64.RawStdEncoding
	salt, err1 := b64.DecodeString(parts[4])
	want, err2 := b64.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false, false
	}
	got := argon2.IDKey([]byte(password), salt, passes, memory, threads, uint32(len(want)))
	ok = subtle.ConstantTimeCompare(got, want) == 1
	return ok, ok && (memory != argonMemory || passes != argonTime || threads != argonThreads)
}

// verifyBetterAuthScrypt matches @better-auth/utils: "hex(salt):hex(key)",
// key = scrypt(NFKC(password), salt as its hex *string*, N=16384, r=16, p=1, 64 bytes).
func verifyBetterAuthScrypt(encoded, password string) bool {
	saltHex, keyHex, found := strings.Cut(encoded, ":")
	if !found || saltHex == "" {
		return false
	}
	want, err := hex.DecodeString(keyHex)
	if err != nil || len(want) != 64 {
		return false
	}
	got, err := scrypt.Key([]byte(norm.NFKC.String(password)), []byte(saltHex), 16384, 16, 1, 64)
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// dummyHash is verified when a sign-in names an unknown account, so the
// response time doesn't reveal whether the account exists.
var dummyHash, _ = HashPassword("not-a-real-password-0000")

func BurnTime(password string) { VerifyPassword(dummyHash, password) }

// NewToken returns 32 random bytes, base64url without padding (43 chars).
func NewToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// HashToken is how tokens are stored: hex SHA-256.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func ValidToken(token string) bool {
	if len(token) != 43 {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(token)
	return err == nil
}

var ErrRateLimited = errors.New("Too many attempts. Wait a few minutes and try again")

// Limiter is a fixed-window counter per key.
// ponytail: in-memory, single process only. Move to a shared store if the app
// ever runs more than one instance.
type Limiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string]*windowCount
}

type windowCount struct {
	start time.Time
	n     int
}

func NewLimiter(limit int, window time.Duration) *Limiter {
	return &Limiter{limit: limit, window: window, hits: map[string]*windowCount{}}
}

func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.hits) > 10_000 {
		for k, w := range l.hits {
			if now.Sub(w.start) > l.window {
				delete(l.hits, k)
			}
		}
	}
	w := l.hits[key]
	if w == nil || now.Sub(w.start) > l.window {
		w = &windowCount{start: now}
		l.hits[key] = w
	}
	w.n++
	return w.n <= l.limit
}
