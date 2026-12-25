// Command gateway runs the LLM inference gateway.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"inference-gateway/internal/balancer"
	"inference-gateway/internal/common"
	"inference-gateway/internal/config"
	"inference-gateway/internal/gateway"
)

func main() {
	path := flag.String("config", "config.json", "path to the config file")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(*path, log); err != nil {
		log.Error("gateway stopped", "error", err)
		os.Exit(1)
	}
}

func run(path string, log *slog.Logger) error {
	cfg, err := config.Load(path, os.Getenv)
	if err != nil {
		return err
	}
	metrics := gateway.NewMetrics()
	chat, err := balancer.NewFromPool("chat", cfg.Chat, common.NewClient(cfg.ResponseHeaderTimeout()), log, metrics)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	addRoutes(mux, cfg, chat)
	g := gateway.New(cfg, log, metrics, mux)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // a second signal kills the process immediately
	return g.Run(ctx)
}
