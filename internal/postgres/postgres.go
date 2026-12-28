// Package postgres connects to a Postgres database.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const connectTimeout = 10 * time.Second

// Connect returns a pool of connections to the database at url, such as
// postgres://user:password@localhost:5432/name. It fails if the database cannot
// be reached. Create one pool, share it, and close it at the end.
func Connect(ctx context.Context, url string) (*pgxpool.Pool, error) {
	if url == "" { // pgx would silently try a local default
		return nil, errors.New("postgres: database URL is required")
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", err)
	}
	if err := pool.Ping(ctx); err != nil { // New does not connect yet
		pool.Close()
		return nil, fmt.Errorf("postgres: %w", err)
	}
	return pool, nil
}
