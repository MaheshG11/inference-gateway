package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"inference-gateway/internal/balancer"
	"inference-gateway/internal/common"
	"inference-gateway/internal/config"
	"inference-gateway/internal/gateway"
	"inference-gateway/internal/session"
)

func TestRoutes(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/auth/verify" {
			io.WriteString(w, `{"user_id":"alice"}`)
			return
		}
		if r.URL.Path == "/v1/chat/sessions/bobs" {
			io.WriteString(w, `{"user_id":"bob"}`)
			return
		}
		if r.URL.Path == "/v1/chat/sessions/s1" {
			io.WriteString(w, `{"user_id":"alice"}`)
			return
		}
		io.WriteString(w, r.URL.Path+" for "+r.Header.Get(session.UserHeader))
	}))
	defer up.Close()
	cfg := &config.Config{
		ResponseHeaderTimeoutSeconds: 5,
		MaxBodyBytes:                 1 << 10,
		Chat:                         config.Pool{Nodes: []config.Node{{Name: "n", URL: up.URL, Slots: 1}}},
		ClientKeys:                   []string{"key"},
	}
	chat, err := balancer.NewFromPool("chat", cfg.Chat, common.NewClient(cfg.ResponseHeaderTimeout()), slog.New(slog.DiscardHandler), gateway.NewMetrics(), session.UserHeader)
	if err != nil {
		t.Fatal(err)
	}
	authNode, err := newAuthNode(up.URL, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	log := slog.New(slog.DiscardHandler)
	addGatewayRoutes(mux, cfg.ClientKeys)
	sessions := newSessions(t, up.URL)
	addAuthRoutes(mux, authNode, sessions, log)
	addChatRoutes(mux, chat, sessions, newChats(t, chat), cfg.MaxBodyBytes, log)

	call := func(method, path, header, value string) (int, string) {
		req := httptest.NewRequest(method, path+"?session_id=s1", strings.NewReader(`{}`))
		req.Header.Set(header, value)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	const public, key, user = "nothing", "X-Api-Key", "Cookie" // what a route needs
	for _, tc := range []struct{ method, path, want, needs string }{
		{"GET", "/healthz", "ok", public},
		{"POST", "/v1/auth/signup", "/v1/auth/signup", public},
		{"POST", "/v1/auth/login", "/v1/auth/login", public},
		{"POST", "/v1/auth/logout", "/v1/auth/logout", public},
		{"GET", "/v1/models", `"data":[]`, key},
		{"POST", "/v1/chat/sessions", "/v1/chat/sessions for alice", user},
		{"POST", "/v1/chat/completions", "/v1/chat/completions for alice", user},
		{"POST", "/v1/messages", "/v1/messages for alice", user},
		{"POST", "/v1/messages/count_tokens", "/v1/messages/count_tokens for alice", user},
	} {
		for header, value := range map[string]string{key: "key", user: "user_token=t1"} {
			code, body := call(tc.method, tc.path, header, value)
			if tc.needs == public || tc.needs == header {
				if code != 200 || !strings.Contains(body, tc.want) {
					t.Errorf("%s with %s: got %d %q, want 200 with %q", tc.path, header, code, body, tc.want)
				}
			} else if code != 401 {
				t.Errorf("%s with only %s: got %d, want 401", tc.path, header, code)
			}
		}
	}
	for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/messages/count_tokens"} {
		req := httptest.NewRequest("POST", path+"?session_id=bobs", strings.NewReader(`{}`))
		req.Header.Set("Cookie", "user_token=t1")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Errorf("%s in another user's session: got %d, want 403", path, rec.Code)
		}
	}
	if code, _ := call("GET", "/v1/auth/verify", user, "user_token=t1"); code != 404 {
		t.Errorf("clients can reach the session check: got %d, want 404", code)
	}
	if code, body := call("GET", "/v1/chat/sessions/s1", user, "user_token=t1"); code < 400 {
		t.Errorf("clients can ask who owns a chat session: got %d %s", code, body)
	}
	if code, _ := call("POST", "/v1/auth/sessions", user, "user_token=t1"); code != 404 {
		t.Errorf("auth still has chat sessions: got %d, want 404", code)
	}
}

func TestAuth(t *testing.T) {
	next := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }
	two := []string{"k1", "k2"}
	for name, tc := range map[string]struct {
		keys          []string
		header, value string
		want          int
	}{
		"x-api-key":       {two, "X-Api-Key", "k1", 204},
		"bearer":          {two, "Authorization", "Bearer k2", 204},
		"lowercase":       {two, "Authorization", "bearer k2", 204},
		"basic scheme":    {two, "Authorization", "Basic k2", 401},
		"wrong key":       {two, "X-Api-Key", "k3", 401},
		"no key":          {two, "X-Other", "", 401},
		"none configured": {nil, "X-Other", "", 204},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set(tc.header, tc.value)
		rec := httptest.NewRecorder()
		auth(tc.keys, config.Anthropic, next).ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d, want %d", name, rec.Code, tc.want)
		}
		if tc.want == 401 && !strings.Contains(rec.Body.String(), `"type":"error"`) {
			t.Errorf("%s: not an Anthropic error: %s", name, rec.Body)
		}
	}
}
