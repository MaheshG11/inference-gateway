// Command chatworker runs one chat node, which speaks the OpenAI chat format.
// Start it once per node in the config.
// Chat sessions are stored in Scylla; answering a chat is still a skeleton (501).
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"strings"
	"time"

	"inference-gateway/internal/chatdb"
	"inference-gateway/internal/scylla"
	"inference-gateway/internal/server"
)

const (
	keyspace = "chat"
	copies   = 3 // of every row, each on another node; one node may fail
)

func main() {
	// Only the gateway may reach this: do not listen on a public address.
	listen := flag.String("listen", "127.0.0.1:8001", "address to listen on")
	flag.Parse()

	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("service", "chatworker"))
	if err := run(*listen, os.Getenv("SCYLLA_HOSTS")); err != nil {
		slog.Error("chatworker stopped", "error", err)
		os.Exit(1)
	}
}

// run serves until the process is told to stop. hosts are the addresses of some
// Scylla nodes, separated by commas.
func run(listen, hosts string) error {
	ctx := context.Background()
	// Unlike Split, this gives no hosts for an empty string, which scylla rejects.
	nodes := strings.FieldsFunc(hosts, func(c rune) bool { return c == ',' || c == ' ' })
	setupCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := scylla.CreateKeyspace(setupCtx, nodes, keyspace, copies); err != nil {
		return err
	}
	db, err := scylla.Connect(nodes, keyspace)
	if err != nil {
		return err
	}
	defer db.Close() // after the last request is done
	chats := chatdb.New(db)
	if err := chats.Migrate(setupCtx); err != nil {
		return err
	}
	return server.Run(ctx, listen, newHandler(chats))
}
