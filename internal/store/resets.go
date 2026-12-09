package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"time"

	"fieldline/internal/auth"
	"fieldline/internal/db"
)

const resetLifetime = time.Hour

// RequestPasswordReset makes a one-time link for the active account with this
// email or username. No such account returns (nil, "", nil); the caller must
// answer the same either way so the form can't be used to find accounts.
func (s *Store) RequestPasswordReset(ctx context.Context, identifier string) (*User, string, error) {
	identifier = strings.ToLower(strings.TrimSpace(identifier))
	var u *User
	token := auth.NewToken()
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		row := tx.QueryRowContext(ctx, `SELECT `+userCols+` FROM users u WHERE (u.username = ? OR u.email = ?) AND u.disabled_at IS NULL`, identifier, identifier)
		if u, err = scanUser(row.Scan); err != nil {
			return err
		}
		now := time.Now()
		// A new link replaces older ones; expired rows from anyone are swept here.
		if _, err := tx.ExecContext(ctx, `DELETE FROM password_resets WHERE user_id = ? OR expires_at <= ?`, u.ID, db.Time(now)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO password_resets (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)`,
			auth.HashToken(token), u.ID, db.Time(now.Add(resetLifetime)), db.Time(now))
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	return u, s.origin + "/projects/?reset=" + url.QueryEscape(token), nil
}

// ResetPassword sets a new password from a reset link and returns the account,
// signed out everywhere else. The link stops working.
func (s *Store) ResetPassword(ctx context.Context, token, password string) (*User, error) {
	hash, err := auth.HashPassword(password)
	if err != nil {
		return nil, invalid("%s", err.Error())
	}
	badLink := fail(400, "This reset link is invalid or has expired. Ask for a new one.")
	if !auth.ValidToken(token) {
		return nil, badLink
	}
	var u *User
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `SELECT `+userCols+` FROM password_resets r JOIN users u ON u.id = r.user_id
			WHERE r.token_hash = ? AND r.expires_at > ? AND u.disabled_at IS NULL`, auth.HashToken(token), db.Now())
		if u, err = scanUser(row.Scan); errors.Is(err, sql.ErrNoRows) {
			return badLink
		} else if err != nil {
			return err
		}
		if err := setPassword(ctx, tx, u.ID, hash); err != nil {
			return err
		}
		return audit(ctx, tx, u.ID, "", "user.password", "%s reset their password by email", describe(ctx, tx, u.ID))
	})
	return u, err
}
