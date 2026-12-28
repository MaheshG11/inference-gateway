package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"inference-gateway/internal/balancer"
	"inference-gateway/internal/common"
	"inference-gateway/internal/config"
	"inference-gateway/internal/session"
	"inference-gateway/internal/worker"
)

// maxAuthBody is plenty for an email and a password. The auth routes are open to
// anyone, so they must not accept large bodies.
const maxAuthBody = 64 << 10

// The add functions below map each public endpoint to its handler. Each takes
// only what its own routes need; main calls them all.

// addGatewayRoutes adds the routes that the gateway answers itself.
func addGatewayRoutes(mux *http.ServeMux, clientKeys []string) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("ok\n"))
	})
	mux.Handle("GET /v1/models", auth(clientKeys, config.OpenAI, listModels))
}

// addAuthRoutes adds the routes that go to the auth node. They are open to
// anyone: a new user has no key or token yet, so the auth node decides.
func addAuthRoutes(mux *http.ServeMux, node *worker.Worker, log *slog.Logger) {
	h := authHandler(node, log)
	mux.HandleFunc("POST /v1/auth/signup", h)
	mux.HandleFunc("POST /v1/auth/login", h)
	mux.HandleFunc("POST /v1/auth/logout", h)
}

// addChatRoutes adds the routes that go to a chat node. They need a logged-in user
// and, except for creating one, a chat session.
func addChatRoutes(mux *http.ServeMux, chat *balancer.Balancer, sessions *session.Checker, maxBody int64, log *slog.Logger) {
	handler := func(format string) http.HandlerFunc {
		return withSession(sessions, format, log, chatHandler(chat, format, maxBody))
	}
	mux.HandleFunc("POST /v1/chat/completions", handler(config.OpenAI))
	mux.HandleFunc("POST /v1/messages", handler(config.Anthropic))
	mux.HandleFunc("POST /v1/messages/count_tokens", handler(config.Anthropic))
	mux.HandleFunc("POST /v1/chat/sessions", func(w http.ResponseWriter, _ *http.Request) {
		// TODO: forward to a chat node once the gateway can check a login that has
		// no chat session yet. Until then forwarding would let anyone in.
		common.NotImplemented(w, "creating a chat session")
	})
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

// withSession calls next only if the user_token cookie belongs to a user who may
// use the chat session in the session_id query parameter.
func withSession(sessions *session.Checker, format string, log *slog.Logger, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// The node gets this query unchanged. With two IDs in it, the node could
		// use the one that was not checked here.
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query["session_id"]) != 1 {
			common.WriteError(w, format, http.StatusBadRequest, "invalid_request_error", "the URL needs exactly one session_id")
			return
		}
		var token string
		if c, err := r.Cookie(session.CookieName); err == nil {
			token = c.Value
		}
		err = sessions.Check(r.Context(), query.Get("session_id"), token)
		switch {
		case err == nil:
			next(w, r)
		case errors.Is(err, session.ErrBadID):
			common.WriteError(w, format, http.StatusBadRequest, "invalid_request_error", err.Error())
		case errors.Is(err, session.ErrNotLoggedIn):
			common.WriteError(w, format, http.StatusUnauthorized, "authentication_error", err.Error())
		case errors.Is(err, session.ErrForbidden):
			common.WriteError(w, format, http.StatusForbidden, "permission_error", err.Error())
		case r.Context().Err() != nil: // client went away
		default:
			log.Warn("session check failed", "error", err)
			common.WriteError(w, format, http.StatusBadGateway, "api_error", "could not check the session")
		}
	}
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

// authHandler passes the request to the auth node and sends back its answer. It
// tries only once: the node may have done the work even if its answer was lost,
// so a retried sign-up could run twice.
func authHandler(node *worker.Worker, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, ok := readBody(w, r, maxAuthBody, config.OpenAI)
		if !ok {
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))

		var answer []byte
		resp, err := node.Process(r)
		if err == nil {
			defer resp.Body.Close()
			answer, err = io.ReadAll(resp.Body)
		}
		if r.Context().Err() != nil { // client went away
			return
		}
		if err != nil {
			log.Warn("auth node failed", "error", err)
			common.WriteError(w, config.OpenAI, http.StatusBadGateway, "api_error", "auth node request failed")
			return
		}
		// CopyHeader drops cookies, but login must be able to set one.
		w.Header()["Set-Cookie"] = resp.Header["Set-Cookie"]
		common.CopyHeader(w, resp)
		w.Write(answer)
	}
}

// readBody returns the whole request body. If that fails it answers the client
// itself and returns false.
func readBody(w http.ResponseWriter, r *http.Request, limit int64, format string) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err == nil {
		return body, true
	}
	status, msg := http.StatusBadRequest, "could not read request body"
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		status, msg = http.StatusRequestEntityTooLarge, "request body too large"
	}
	common.WriteError(w, format, status, "invalid_request_error", msg)
	return nil, false
}
