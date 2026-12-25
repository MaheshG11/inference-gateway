package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"inference-gateway/internal/balancer"
	"inference-gateway/internal/common"
	"inference-gateway/internal/config"
)

// addRoutes maps each public endpoint to its handler. Add new endpoints here;
// everything except health checks should go through auth.
func addRoutes(mux *http.ServeMux, cfg *config.Config, chat *balancer.Balancer) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("ok\n"))
	})
	mux.Handle("GET /v1/models", auth(cfg.ClientKeys, config.OpenAI, listModels))
	mux.Handle("POST /v1/chat/completions", auth(cfg.ClientKeys, config.OpenAI, chatHandler(chat, config.OpenAI, cfg.MaxBodyBytes)))
	mux.Handle("POST /v1/messages", auth(cfg.ClientKeys, config.Anthropic, chatHandler(chat, config.Anthropic, cfg.MaxBodyBytes)))
	mux.Handle("POST /v1/messages/count_tokens", auth(cfg.ClientKeys, config.Anthropic, chatHandler(chat, config.Anthropic, cfg.MaxBodyBytes)))
}

// auth accepts one of keys as a bearer token or in x-api-key, so both OpenAI
// and Anthropic SDKs work unmodified. With no keys it lets every request in;
// config.Load allows that only on a loopback address.
func auth(keys []string, format string, next http.HandlerFunc) http.Handler {
	var sums [][sha256.Size]byte
	for _, k := range keys {
		sums = append(sums, sha256.Sum256([]byte(k)))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(sums) > 0 {
			key := r.Header.Get("X-Api-Key")
			if scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
				key = tok
			}
			sum := sha256.Sum256([]byte(key))
			ok := 0
			for _, k := range sums {
				ok |= subtle.ConstantTimeCompare(sum[:], k[:])
			}
			if ok != 1 {
				common.WriteError(w, format, http.StatusUnauthorized, "authentication_error", "invalid gateway API key")
				return
			}
		}
		next(w, r)
	})
}

// listModels returns an empty list until providers are added.
func listModels(w http.ResponseWriter, _ *http.Request) {
	common.WriteJSON(w, http.StatusOK, map[string]any{"object": "list", "data": []any{}})
}

// chatHandler reads the request and lets lb answer it, as a stream if the
// client asked for one. The body is read before a node is taken, so a slow
// upload does not occupy one.
func chatHandler(lb *balancer.Balancer, format string, maxBody int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			status, msg := http.StatusBadRequest, "could not read request body"
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				status, msg = http.StatusRequestEntityTooLarge, "request body too large"
			}
			common.WriteError(w, format, status, "invalid_request_error", msg)
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		// An invalid body counts as "not a stream"; the node will reject it.
		if json.Unmarshal(body, &req) == nil && req.Stream {
			lb.ForwardStream(w, r, body, format)
		} else {
			lb.Forward(w, r, body, format)
		}
	}
}
