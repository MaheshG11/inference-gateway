// Command authworker runs the auth node: users and their logins.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"time"

	"inference-gateway/internal/postgres"
	"inference-gateway/internal/server"
	"inference-gateway/internal/userdb"
)

func main() {
	// Only the gateway may reach this: do not listen on a public address.
	listen := flag.String("listen", "127.0.0.1:8101", "address to listen on")
	flag.Parse()

	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("service", "authworker"))
	// The URL holds a password, so it is not a flag: other users could see those.
	if err := run(*listen, os.Getenv("DATABASE_URL")); err != nil {
		slog.Error("authworker stopped", "error", err)
		os.Exit(1)
	}
}

func run(listen, databaseURL string) error {
	ctx := context.Background()
	db, err := postgres.Connect(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer db.Close() // after the last request is done
	users := userdb.New(db)
	migrateCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := users.Migrate(migrateCtx); err != nil {
		return err
	}
	return server.Run(ctx, listen, newHandler(users))
}
