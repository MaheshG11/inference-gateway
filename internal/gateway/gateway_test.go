package gateway

import (
	"bufio"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"inference-gateway/internal/config"
)

func upstream(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

func start(t *testing.T, providers map[string]config.Provider, targets ...config.Target) string {
	t.Helper()
	return startWith(t, NewMetrics(), providers, targets...)
}

func startWith(t *testing.T, m *Metrics, providers map[string]config.Provider, targets ...config.Target) string {
	t.Helper()
	s := httptest.NewServer(New(&config.Config{
		ResponseHeaderTimeoutSeconds: 5,
		MaxBodyBytes:                 1 << 10,
		Providers:                    providers,
		Models:                       map[string][]config.Target{"m": targets},
		ClientKeys:                   []string{"client-key"},
	}, slog.New(slog.DiscardHandler), m))
	t.Cleanup(s.Close)
	return s.URL
}

func post(t *testing.T, url, body string, hdr map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), "POST", url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer client-key")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestAnthropicForwarding(t *testing.T) {
	up := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path != "/v1/messages" || body["model"] != "real" || body["future_field"] != "<kept>" {
			t.Errorf("unexpected request %s %v", r.URL.Path, body)
		}
		if r.Header.Get("X-Api-Key") != "provider-key" || r.Header.Get("Authorization") != "" {
			t.Errorf("wrong credentials: %v", r.Header)
		}
		if r.Header.Get("Anthropic-Version") != "v" || r.Header.Get("Anthropic-Beta") != "b" {
			t.Errorf("anthropic headers lost: %v", r.Header)
		}
		io.WriteString(w, "{}")
	})
	gw := start(t, map[string]config.Provider{"a": {Type: config.Anthropic, BaseURL: up, APIKey: "provider-key"}},
		config.Target{Provider: "a", Model: "real"})
	resp := post(t, gw+"/v1/messages", `{"model":"m","future_field":"<kept>"}`,
		map[string]string{"Anthropic-Version": "v", "Anthropic-Beta": "b"})
	if resp.StatusCode != 200 {
		t.Errorf("status %d", resp.StatusCode)
	}
}

func TestFallback(t *testing.T) {
	status := func(code int) string {
		return upstream(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) })
	}
	good := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good-key" {
			t.Errorf("wrong key: %q", r.Header.Get("Authorization"))
		}
	})
	providers := map[string]config.Provider{
		"down":    {Type: config.OpenAI, BaseURL: "http://127.0.0.1:1"},
		"limited": {Type: config.OpenAI, BaseURL: status(429)},
		"broken":  {Type: config.OpenAI, BaseURL: status(503)},
		"reject":  {Type: config.OpenAI, BaseURL: status(400)},
		"good":    {Type: config.OpenAI, BaseURL: good, APIKey: "good-key"},
	}
	for _, tc := range []struct {
		order string
		want  int
	}{
		{"down limited broken good", 200},
		{"reject good", 400}, // client errors are not retried
		{"good broken", 200},
		{"down limited", 429}, // the last upstream answer is relayed
		{"limited down", 502},
	} {
		var targets []config.Target
		for _, p := range strings.Fields(tc.order) {
			targets = append(targets, config.Target{Provider: p, Model: "x"})
		}
		resp := post(t, start(t, providers, targets...)+"/v1/chat/completions", `{"model":"m"}`, nil)
		if resp.StatusCode != tc.want {
			t.Errorf("%s: got %d, want %d", tc.order, resp.StatusCode, tc.want)
		}
	}
}

func TestStreamsIncrementally(t *testing.T) {
	release := make(chan struct{})
	up := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, "data: two\n\n")
	})
	gw := start(t, map[string]config.Provider{"o": {Type: config.OpenAI, BaseURL: up}}, config.Target{Provider: "o", Model: "m"})
	r := bufio.NewReader(post(t, gw+"/v1/chat/completions", `{"model":"m","stream":true}`, nil).Body)
	// The second event is held back until the first has been received.
	if line, err := r.ReadString('\n'); line != "data: one\n" {
		t.Fatalf("got %q, %v", line, err)
	}
	close(release)
	if rest, err := io.ReadAll(r); err != nil || !strings.Contains(string(rest), "data: two") {
		t.Errorf("got %q, %v", rest, err)
	}
}

func TestBrokenStreamIsVisibleToClient(t *testing.T) {
	up := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	gw := start(t, map[string]config.Provider{"o": {Type: config.OpenAI, BaseURL: up}}, config.Target{Provider: "o", Model: "m"})
	if _, err := io.ReadAll(post(t, gw+"/v1/chat/completions", `{"model":"m"}`, nil).Body); err == nil {
		t.Error("truncated stream looked complete")
	}
}

func TestRejections(t *testing.T) {
	gw := start(t, map[string]config.Provider{"o": {Type: config.OpenAI, BaseURL: "http://127.0.0.1:1"}}, config.Target{Provider: "o", Model: "m"})
	for name, tc := range map[string]struct {
		path, body, key string
		want            int
	}{
		"bad key":       {"/v1/chat/completions", `{"model":"m"}`, "nope", 401},
		"unknown model": {"/v1/chat/completions", `{"model":"zzz"}`, "client-key", 404},
		"wrong format":  {"/v1/messages", `{"model":"m"}`, "client-key", 400},
		"not json":      {"/v1/chat/completions", `nope`, "client-key", 400},
		"no model":      {"/v1/chat/completions", `{}`, "client-key", 400},
		"too large":     {"/v1/chat/completions", strings.Repeat("x", 2<<10), "client-key", 413},
	} {
		if resp := post(t, gw+tc.path, tc.body, map[string]string{"Authorization": "Bearer " + tc.key}); resp.StatusCode != tc.want {
			t.Errorf("%s: got %d, want %d", name, resp.StatusCode, tc.want)
		}
	}
}
