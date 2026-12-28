// Package userdb stores users and their logins in Postgres.
package userdb

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound   = errors.New("user not found")
	ErrEmailTaken = errors.New("email is already used")
)

// uniqueViolation is the Postgres error code for breaking a unique index.
const uniqueViolation = "23505"

//go:embed schema.sql
var schema string

// User is one row of the users table.
type User struct {
	ID           string
	Email        string
	PasswordHash string // never the password itself
	Active       bool   // false blocks the user
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Store is safe for concurrent use.
type Store struct {
	db *pgxpool.Pool
}

func New(db *pgxpool.Pool) *Store { return &Store{db: db} }

// Migrate creates the tables that are missing. It does not change existing ones.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, schema); err != nil {
		return fmt.Errorf("create user tables: %w", err)
	}
	return nil
}

const columns = "id, email, password_hash, active, created_at, updated_at"

// Create adds an active user. It returns ErrEmailTaken if the email is used.
func (s *Store) Create(ctx context.Context, email, passwordHash string) (User, error) {
	return s.one(ctx, "INSERT INTO users (email, password_hash) VALUES ($1, $2) RETURNING "+columns, email, passwordHash)
}

func (s *Store) GetByID(ctx context.Context, id string) (User, error) {
	if !validID(id) {
		return User{}, ErrNotFound
	}
	return s.one(ctx, "SELECT "+columns+" FROM users WHERE id = $1", id)
}

// GetByEmail ignores upper and lower case.
func (s *Store) GetByEmail(ctx context.Context, email string) (User, error) {
	return s.one(ctx, "SELECT "+columns+" FROM users WHERE lower(email) = lower($1)", email)
}

// Update saves the email, password hash and active flag of the user with u.ID,
// and returns the saved user.
func (s *Store) Update(ctx context.Context, u User) (User, error) {
	if !validID(u.ID) {
		return User{}, ErrNotFound
	}
	return s.one(ctx, `UPDATE users SET email = $2, password_hash = $3, active = $4, updated_at = now()
		WHERE id = $1 RETURNING `+columns, u.ID, u.Email, u.PasswordHash, u.Active)
}

// Delete removes the user for good. To block one, set Active to false instead.
func (s *Store) Delete(ctx context.Context, id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	tag, err := s.db.Exec(ctx, "DELETE FROM users WHERE id = $1", id)
	if err != nil {
		return fmt.Errorf("users: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// one runs a query that returns one user.
func (s *Store) one(ctx context.Context, sql string, args ...any) (User, error) {
	var u User
	err := s.db.QueryRow(ctx, sql, args...).
		Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Active, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == uniqueViolation {
		return User{}, ErrEmailTaken
	}
	if err != nil {
		return User{}, fmt.Errorf("users: %w", err)
	}
	return u, nil
}

// validID reports whether id is a UUID. Postgres would answer anything else
// with an error, but it just means that there is no such user.
func validID(id string) bool {
	var u pgtype.UUID
	return u.Scan(id) == nil
}
