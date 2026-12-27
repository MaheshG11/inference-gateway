// Command authworker runs the auth node: sign-up, login and chat sessions.
// It is a skeleton: requests are read and checked, then answered with 501.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"

	"inference-gateway/internal/server"
)

func main() {
	// Only the gateway may reach this: do not listen on a public address.
	listen := flag.String("listen", "127.0.0.1:8101", "address to listen on")
	flag.Parse()

	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("service", "authworker"))
	if err := server.Run(context.Background(), *listen, newHandler()); err != nil {
		slog.Error("authworker stopped", "error", err)
		os.Exit(1)
	}
}
