package main

import (
	"bufio"
	"fmt"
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

func fakeNode(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

// start runs a gateway whose chat pool has one slot on each of the nodes.
func start(t *testing.T, maxWaiting int, urls ...string) string {
	t.Helper()
	return startWith(t, gateway.NewMetrics(), maxWaiting, urls...)
}

func startWith(t *testing.T, m *gateway.Metrics, maxWaiting int, urls ...string) string {
	t.Helper()
	cfg := &config.Config{
		ResponseHeaderTimeoutSeconds: 5,
		MaxBodyBytes:                 1 << 10,
		Chat:                         config.Pool{MaxWaiting: maxWaiting},
	}
	for i, u := range urls {
		cfg.Chat.Nodes = append(cfg.Chat.Nodes, config.Node{Name: fmt.Sprintf("n%d", i+1), URL: u, Slots: 1})
	}
	log := slog.New(slog.DiscardHandler)
	chat, err := balancer.NewFromPool("chat", cfg.Chat, common.NewClient(cfg.ResponseHeaderTimeout()), log, m, session.UserHeader)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	// Everyone is alice.
	sessions := newSessions(t, fakeNode(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"user_id":"alice"}`)
	}))
	addChatRoutes(mux, chat, sessions, newChats(t, askFunc(everyChatIsAlices)), cfg.MaxBodyBytes, log)
	s := httptest.NewServer(gateway.New(cfg, log, m, mux))
	t.Cleanup(s.Close)
	return s.URL
}

// post sends a request as a logged-in user with a session, unless url or hdr say
// otherwise.
func post(t *testing.T, url, body string, hdr map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), "POST", url, strings.NewReader(body))
	if req.URL.RawQuery == "" {
		req.URL.RawQuery = "session_id=s1"
	}
	req.Header.Set("Cookie", "user_token=t1")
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

const down = "http://127.0.0.1:1"

func TestRequestReachesNodeUnchanged(t *testing.T) {
	const body = `{"model":"any","future_field":"<kept>"}`
	gw := start(t, 0, fakeNode(t, func(w http.ResponseWriter, r *http.Request) {
		if got, _ := io.ReadAll(r.Body); r.URL.String() != "/v1/messages?beta=true&session_id=s1" || string(got) != body {
			t.Errorf("node got %s %s", r.URL, got)
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Anthropic-Version") != "v" || r.Header.Get(session.UserHeader) != "alice" {
			t.Errorf("wrong headers: %v", r.Header)
		}
		w.Header().Set("Set-Cookie", "node=1")
	}))
	resp := post(t, gw+"/v1/messages?beta=true&session_id=s1", body, map[string]string{"Anthropic-Version": "v", "Authorization": "Bearer x"})
	if resp.StatusCode != 200 || resp.Header.Get("Set-Cookie") != "" {
		t.Errorf("got %d with cookie %q, want 200 without one", resp.StatusCode, resp.Header.Get("Set-Cookie"))
	}
}

func TestSpreadsRequestsOverNodes(t *testing.T) {
	var urls []string
	for _, name := range []string{"a", "b", "c"} {
		urls = append(urls, fakeNode(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, name) }))
	}
	gw := start(t, 0, urls...)
	got := map[string]int{}
	for range 6 {
		body, _ := io.ReadAll(post(t, gw+"/v1/chat/completions", `{}`, nil).Body)
		got[string(body)]++
	}
	if got["a"] != 2 || got["b"] != 2 || got["c"] != 2 {
		t.Errorf("got %v, want 2 each", got)
	}
}

func TestRetriesOnAnotherNode(t *testing.T) {
	status := func(code int) string {
		return fakeNode(t, func(w http.ResponseWriter, r *http.Request) {
			if body, _ := io.ReadAll(r.Body); string(body) != "{}" {
				t.Errorf("retry lost the body, got %q", body)
			}
			w.WriteHeader(code)
		})
	}
	for name, tc := range map[string]struct {
		urls []string
		want int
	}{
		"third works":        {[]string{down, status(503), status(200)}, 200},
		"rate limited":       {[]string{status(429), status(200)}, 200},
		"client error":       {[]string{status(400), status(200)}, 400}, // not retried
		"last answer passed": {[]string{down, down, status(503)}, 503},
		"all down":           {[]string{down, down, down}, 502},
		"only node down":     {[]string{down}, 502},
	} {
		gw := start(t, 0, tc.urls...)
		if resp := post(t, gw+"/v1/chat/completions", `{}`, nil); resp.StatusCode != tc.want {
			t.Errorf("%s: got %d, want %d", name, resp.StatusCode, tc.want)
		}
	}
}

func TestWaitsForFreeNodeThenRefuses(t *testing.T) {
	arrived, finish := make(chan struct{}, 2), make(chan struct{})
	gw := start(t, 1, fakeNode(t, func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		select {
		case <-finish:
		case <-r.Context().Done():
		}
	}))
	codes := make(chan int, 3)
	send := func() { codes <- post(t, gw+"/v1/chat/completions", `{}`, nil).StatusCode }
	go send()
	<-arrived // the only slot is taken
	// One of these two waits and the other is refused.
	go send()
	go send()
	if code := <-codes; code != 503 {
		t.Errorf("got %d, want 503 while the line is full", code)
	}
	close(finish)
	for range 2 {
		if code := <-codes; code != 200 {
			t.Errorf("got %d, want 200", code)
		}
	}
}

func TestStreamsIncrementally(t *testing.T) {
	release := make(chan struct{})
	up := fakeNode(t, func(w http.ResponseWriter, r *http.Request) {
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
	gw := start(t, 0, up)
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
	up := fakeNode(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	gw := start(t, 0, up)
	if _, err := io.ReadAll(post(t, gw+"/v1/chat/completions", `{"stream":true}`, nil).Body); err == nil {
		t.Error("truncated stream looked complete")
	}
	// The slot must be free again, although the handler panicked. With no
	// waiting allowed, a lost slot would give 503.
	if resp := post(t, gw+"/v1/chat/completions", `{"stream":true}`, nil); resp.StatusCode != 200 {
		t.Errorf("got %d after a broken stream, want 200", resp.StatusCode)
	}
}

func TestBrokenAnswerIsRetriedUnlessStreaming(t *testing.T) {
	broken := func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "half an ans")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
	good := func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "whole answer") }
	gw := start(t, 0, fakeNode(t, broken), fakeNode(t, good))
	resp := post(t, gw+"/v1/chat/completions", `{"stream":false}`, nil)
	if body, err := io.ReadAll(resp.Body); resp.StatusCode != 200 || string(body) != "whole answer" {
		t.Errorf("got %d %q, %v", resp.StatusCode, body, err)
	}
	gw = start(t, 0, fakeNode(t, broken))
	if resp := post(t, gw+"/v1/chat/completions", `{}`, nil); resp.StatusCode != 502 {
		t.Errorf("always broken: got %d, want 502", resp.StatusCode)
	}
}

func TestRejectsLargeBody(t *testing.T) {
	gw := start(t, 0, down)
	if resp := post(t, gw+"/v1/chat/completions", strings.Repeat("x", 2<<10), nil); resp.StatusCode != 413 {
		t.Errorf("got %d, want 413", resp.StatusCode)
	}
}
