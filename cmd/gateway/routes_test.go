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
	addRoutes(mux, cfg, chat, authNode, slog.New(slog.DiscardHandler))

	call := func(method, path, key string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
		req.Header.Set("X-Api-Key", key)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	for _, tc := range []struct {
		method, path, want string
		public             bool
	}{
		{"GET", "/healthz", "ok", true},
		{"POST", "/v1/auth/signup", "/v1/auth/signup", true},
		{"POST", "/v1/auth/login", "/v1/auth/login", true},
		{"POST", "/v1/auth/sessions", "/v1/auth/sessions", true},
		{"GET", "/v1/models", `"data":[]`, false},
		{"POST", "/v1/chat/completions", "/v1/chat/completions", false},
		{"POST", "/v1/messages", "/v1/messages", false},
		{"POST", "/v1/messages/count_tokens", "/v1/messages/count_tokens", false},
	} {
		if code, body := call(tc.method, tc.path, "key"); code != 200 || !strings.Contains(body, tc.want) {
			t.Errorf("%s: got %d %q, want 200 with %q", tc.path, code, body, tc.want)
		}
		want := 401
		if tc.public {
			want = 200
		}
		if code, _ := call(tc.method, tc.path, "wrong"); code != want {
			t.Errorf("%s with a wrong key: got %d, want %d", tc.path, code, want)
		}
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
