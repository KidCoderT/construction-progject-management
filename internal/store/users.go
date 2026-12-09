package store

import (
	"context"
	"database/sql"
	"errors"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"fieldline/internal/auth"
	"fieldline/internal/db"
)

type PlatformRole string

const (
	Superadmin PlatformRole = "superadmin"
	Admin      PlatformRole = "admin"
	Member     PlatformRole = "member"
)

type User struct {
	ID           string       `json:"id"`
	Email        string       `json:"email"`
	Username     string       `json:"username"`
	Name         string       `json:"name"`
	PlatformRole PlatformRole `json:"platformRole"`
}

// CanCreateProjects: only platform admins start projects; everyone else is invited.
func (u *User) CanCreateProjects() bool {
	return u.PlatformRole == Admin || u.PlatformRole == Superadmin
}

const userCols = `u.id, u.email, u.username, u.name, u.platform_role`

func scanUser(scan func(...any) error, extra ...any) (*User, error) {
	var u User
	err := scan(append([]any{&u.ID, &u.Email, &u.Username, &u.Name, &u.PlatformRole}, extra...)...)
	return &u, err
}

var usernamePattern = regexp.MustCompile(`^[a-z0-9_.]{3,30}$`)

func normalizeUsername(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if !usernamePattern.MatchString(s) {
		return "", invalid("Username must be 3–30 letters, numbers, underscores or dots")
	}
	return s, nil
}

func normalizeEmail(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	addr, err := mail.ParseAddress(s)
	if err != nil || addr.Address != s || len(s) > 254 {
		return "", invalid("Enter a valid email address")
	}
	return s, nil
}

// HasAccount reports whether email belongs to an account. An invalid address
// is a 400.
func (s *Store) HasAccount(ctx context.Context, email string) (bool, error) {
	email, err := normalizeEmail(email)
	if err != nil {
		return false, err
	}
	err = s.db.R.QueryRowContext(ctx, `SELECT 1 FROM users WHERE email = ?`, email).Scan(new(int))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

type NewUser struct {
	Email    string
	Username string
	Name     string
	Password string
	Role     PlatformRole
}

func (in *NewUser) normalize() (hash string, err error) {
	if in.Email, err = normalizeEmail(in.Email); err != nil {
		return "", err
	}
	if in.Username, err = normalizeUsername(in.Username); err != nil {
		return "", err
	}
	if in.Name, err = text("Name", in.Name, 1, 80); err != nil {
		return "", err
	}
	if in.Role == "" {
		in.Role = Member
	}
	if err := oneOf("Role", string(in.Role), string(Superadmin), string(Admin), string(Member)); err != nil {
		return "", err
	}
	hash, err = auth.HashPassword(in.Password)
	if err != nil {
		return "", invalid("%s", err.Error())
	}
	return hash, nil
}

// CreateUser is the trusted path used by the CLI and the demo seed.
// Any open invitations for the email are accepted in the same transaction.
func (s *Store) CreateUser(ctx context.Context, in NewUser) (*User, error) {
	hash, err := in.normalize()
	if err != nil {
		return nil, err
	}
	var u *User
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		u, err = createUser(ctx, tx, in, hash)
		if err != nil {
			return err
		}
		if _, err = acceptOpenInvitations(ctx, tx, u); err != nil {
			return err
		}
		return audit(ctx, tx, "", "", "user.create", "Created %s as %s", describe(ctx, tx, u.ID), u.PlatformRole)
	})
	return u, err
}

func createUser(ctx context.Context, tx *sql.Tx, in NewUser, hash string) (*User, error) {
	var taken string
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN email = ? THEN 'email' ELSE 'username' END FROM users WHERE email = ? OR username = ? LIMIT 1`,
		in.Email, in.Email, in.Username).Scan(&taken)
	switch {
	case err == nil && taken == "email":
		return nil, fail(409, "An account already exists for this email")
	case err == nil:
		return nil, fail(409, "That username is taken")
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}
	now := db.Now()
	u := &User{ID: db.NewID(), Email: in.Email, Username: in.Username, Name: in.Name, PlatformRole: in.Role}
	_, err = tx.ExecContext(ctx, `INSERT INTO users (id, email, username, name, password_hash, platform_role, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, u.ID, u.Email, u.Username, u.Name, hash, u.PlatformRole, now, now)
	return u, err
}

func (s *Store) CountUsers(ctx context.Context) (n int, err error) {
	err = s.db.R.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return n, err
}

var errBadLogin = fail(401, "Invalid email, username or password")

// Authenticate accepts an email or a username. Unknown accounts take as long
// as wrong passwords, and both get the same message.
func (s *Store) Authenticate(ctx context.Context, identifier, password string) (*User, error) {
	identifier = strings.ToLower(strings.TrimSpace(identifier))
	column := "username"
	if strings.Contains(identifier, "@") {
		column = "email"
	}
	var hash string
	var disabled *string
	row := s.db.R.QueryRowContext(ctx, `SELECT `+userCols+`, u.password_hash, u.disabled_at FROM users u WHERE u.`+column+` = ?`, identifier)
	u, err := scanUser(row.Scan, &hash, &disabled)
	if errors.Is(err, sql.ErrNoRows) {
		auth.BurnTime(password)
		return nil, errBadLogin
	}
	if err != nil {
		return nil, err
	}
	ok, rehash := auth.VerifyPassword(hash, password)
	if !ok || disabled != nil {
		return nil, errBadLogin
	}
	if rehash {
		// Upgrade legacy scrypt hashes to argon2id. Best effort: a failure
		// here must not block a correct sign-in; it retries next time.
		if fresh, err := auth.HashPassword(password); err == nil {
			s.db.W.ExecContext(ctx, `UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?`, fresh, db.Now(), u.ID)
		}
	}
	return u, nil
}

// SetPassword replaces the password and signs the user out everywhere.
func (s *Store) SetPassword(ctx context.Context, identifier, password string) (*User, error) {
	hash, err := auth.HashPassword(password)
	if err != nil {
		return nil, invalid("%s", err.Error())
	}
	identifier = strings.ToLower(strings.TrimSpace(identifier))
	var u *User
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `SELECT `+userCols+` FROM users u WHERE u.username = ? OR u.email = ?`, identifier, identifier)
		if u, err = scanUser(row.Scan); err != nil {
			return notFoundIf(err, "No account with that username or email")
		}
		if err := setPassword(ctx, tx, u.ID, hash); err != nil {
			return err
		}
		return audit(ctx, tx, "", "", "user.password", "Reset the password of %s", describe(ctx, tx, u.ID))
	})
	return u, err
}

// setPassword replaces the hash, signs the account out everywhere and voids
// any reset links.
func setPassword(ctx context.Context, tx *sql.Tx, userID, hash string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?`, hash, db.Now(), userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM password_resets WHERE user_id = ?`, userID)
	return err
}

// --- sessions -------------------------------------------------------------------

const (
	SessionMaxAge   = 90 * 24 * time.Hour // absolute lifetime
	sessionIdle     = 30 * 24 * time.Hour // signed out after this long unused
	sessionTouchGap = time.Hour           // limits last_seen writes to one per hour
)

func (s *Store) CreateSession(ctx context.Context, userID, ip, userAgent string) (string, error) {
	token := auth.NewToken()
	now := time.Now()
	if len(userAgent) > 300 {
		userAgent = userAgent[:300]
	}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, ip, user_agent, created_at, last_seen_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, auth.HashToken(token), userID, ip, userAgent, db.Time(now), db.Time(now), db.Time(now.Add(SessionMaxAge))); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE users SET last_seen_at = ? WHERE id = ?`, db.Time(now), userID)
		return err
	})
	return token, err
}

// SessionUser returns the signed-in user, or nil when the token is missing,
// expired, idle too long, or belongs to a disabled account.
func (s *Store) SessionUser(ctx context.Context, token string) (*User, error) {
	if !auth.ValidToken(token) {
		return nil, nil
	}
	now := time.Now()
	hash := auth.HashToken(token)
	var lastSeen string
	row := s.db.R.QueryRowContext(ctx, `SELECT `+userCols+`, s.last_seen_at FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ? AND s.last_seen_at > ? AND u.disabled_at IS NULL`,
		hash, db.Time(now), db.Time(now.Add(-sessionIdle)))
	u, err := scanUser(row.Scan, &lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if lastSeen < db.Time(now.Add(-sessionTouchGap)) {
		s.db.Tx(ctx, func(tx *sql.Tx) error { // best effort, like the touch itself
			tx.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE token_hash = ?`, db.Time(now), hash)
			_, err := tx.ExecContext(ctx, `UPDATE users SET last_seen_at = ? WHERE id = ?`, db.Time(now), u.ID)
			return err
		})
	}
	return u, nil
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.W.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, auth.HashToken(token))
	return err
}
