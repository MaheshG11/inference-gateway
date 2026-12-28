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
	"time"

	"inference-gateway/internal/balancer"
	"inference-gateway/internal/common"
	"inference-gateway/internal/config"
	"inference-gateway/internal/gateway"
	"inference-gateway/internal/session"
	"inference-gateway/internal/worker"
)

// authTimeout limits a whole call to the auth node, from connecting to the last
// byte of the answer.
const authTimeout = 10 * time.Second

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
	chat, err := balancer.NewFromPool("chat", cfg.Chat, common.NewClient(cfg.ResponseHeaderTimeout()), log, metrics, session.UserHeader)
	if err != nil {
		return err
	}
	authNode, err := newAuthNode(cfg.Auth.URL, authTimeout)
	if err != nil {
		return err
	}
	sessions, err := session.New(authNode, cfg.Auth.SessionCacheGB, cfg.Auth.SessionTTL())
	if err != nil {
		return err
	}
	chats, err := session.NewChats(chat, cfg.ChatSessionCacheGB)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	addGatewayRoutes(mux, cfg.ClientKeys)
	addAuthRoutes(mux, authNode, sessions, log)
	addChatRoutes(mux, chat, sessions, chats, cfg.MaxBodyBytes, log)
	g := gateway.New(cfg, log, metrics, mux)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // a second signal kills the process immediately
	return g.Run(ctx)
}

// newAuthNode returns the auth node. It has its own client, because a login must
// not wait as long as a chat answer may. It is the only node that is sent the
// client's cookies, which carry the user's token.
func newAuthNode(url string, timeout time.Duration) (*worker.Worker, error) {
	client := common.NewClient(timeout)
	client.Timeout = timeout
	// Only a balancer uses the slots, and there is none here.
	return worker.New("auth", url, 1, client, "Cookie")
}
