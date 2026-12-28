package userdb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// MaxLogins is on how many devices a user can be logged in at the same time.
const MaxLogins = 5

var ErrNoLogin = errors.New("login does not exist or has expired")

// AddLogin saves a login that lasts for lifetime. If the user already has MaxLogins,
// the oldest one ends. It returns ErrNotFound if the user is missing or blocked.
func (s *Store) AddLogin(ctx context.Context, userID string, tokenHash []byte, lifetime time.Duration) error {
	if lifetime <= 0 {
		return errors.New("logins: lifetime must be positive")
	}
	if !validID(userID) {
		return ErrNotFound
	}
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// The lock makes logins of the same user take turns. Otherwise two at once
		// could both see four others and end up as six.
		var id string
		err := tx.QueryRow(ctx, "SELECT id FROM users WHERE id = $1 AND active FOR UPDATE", userID).Scan(&id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM login_sessions WHERE user_id = $1 AND expires_at <= clock_timestamp()", userID); err != nil {
			return err
		}
		// Keep the newest ones, with room for one more.
		if _, err := tx.Exec(ctx, `DELETE FROM login_sessions WHERE token_hash IN (
			SELECT token_hash FROM login_sessions WHERE user_id = $1
			ORDER BY logged_in_at DESC OFFSET $2)`, userID, MaxLogins-1); err != nil {
			return err
		}
		// Not now(): that is when the transaction began, before waiting for the lock.
		_, err = tx.Exec(ctx, `INSERT INTO login_sessions (token_hash, user_id, logged_in_at, expires_at)
			SELECT $1, $2, t, t + $3::interval FROM clock_timestamp() AS t`, tokenHash, userID, lifetime)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("logins: %w", err)
	}
	return nil
}

// UserByToken returns who is logged in with the token and how long that login still
// lasts. It returns ErrNoLogin if it has ended or the user is blocked.
func (s *Store) UserByToken(ctx context.Context, tokenHash []byte) (userID string, left time.Duration, err error) {
	err = s.db.QueryRow(ctx, `SELECT u.id, l.expires_at - now()
		FROM login_sessions l JOIN users u ON u.id = l.user_id
		WHERE l.token_hash = $1 AND l.expires_at > now() AND u.active`, tokenHash).Scan(&userID, &left)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, ErrNoLogin
	}
	if err != nil {
		return "", 0, fmt.Errorf("logins: %w", err)
	}
	return userID, left, nil
}

// DeleteLogin ends a login. It is not an error if it has already ended.
func (s *Store) DeleteLogin(ctx context.Context, tokenHash []byte) error {
	if _, err := s.db.Exec(ctx, "DELETE FROM login_sessions WHERE token_hash = $1", tokenHash); err != nil {
		return fmt.Errorf("logins: %w", err)
	}
	return nil
}
