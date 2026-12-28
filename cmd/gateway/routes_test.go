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
)

func TestRoutes(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.URL.Path)
	}))
	defer up.Close()
	cfg := &config.Config{
		ResponseHeaderTimeoutSeconds: 5,
		MaxBodyBytes:                 1 << 10,
		Chat:                         config.Pool{Nodes: []config.Node{{Name: "n", URL: up.URL, Slots: 1}}},
		ClientKeys:                   []string{"key"},
	}
	chat, err := balancer.NewFromPool("chat", cfg.Chat, common.NewClient(cfg.ResponseHeaderTimeout()), slog.New(slog.DiscardHandler), gateway.NewMetrics())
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
	addAuthRoutes(mux, authNode, log)
	addChatRoutes(mux, chat, newSessions(t, up.URL), cfg.MaxBodyBytes, log)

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
		{"POST", "/v1/chat/completions", "/v1/chat/completions", user},
		{"POST", "/v1/messages", "/v1/messages", user},
		{"POST", "/v1/messages/count_tokens", "/v1/messages/count_tokens", user},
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
	if code, _ := call("GET", "/v1/auth/verify", user, "user_token=t1"); code != 404 {
		t.Errorf("clients can reach the session check: got %d, want 404", code)
	}
	if code, _ := call("POST", "/v1/auth/sessions", user, "user_token=t1"); code != 404 {
		t.Errorf("auth still has chat sessions: got %d, want 404", code)
	}
	// The node would answer 200, so 501 shows that the request did not reach it.
	if code, _ := call("POST", "/v1/chat/sessions", user, "user_token=t1"); code != 501 {
		t.Errorf("creating a chat session: got %d, want 501", code)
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
