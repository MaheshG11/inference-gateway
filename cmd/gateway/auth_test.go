package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// startAuth serves the auth handler in front of the node at url.
func startAuth(t *testing.T, url string, timeout time.Duration) string {
	t.Helper()
	node, err := newAuthNode(url, timeout)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(authHandler(node, slog.New(slog.DiscardHandler)))
	t.Cleanup(s.Close)
	return s.URL
}

func TestAuthNodeGetsRequestAndAnswers(t *testing.T) {
	gw := startAuth(t, fakeNode(t, func(w http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); string(body) != `{"a":1}` || r.ContentLength != 7 {
			t.Errorf("node got %q, length %d", body, r.ContentLength)
		}
		if r.Header.Get("Cookie") != "token=t1" || r.Header.Get("Authorization") != "" || r.URL.RawQuery != "session_id=s1" {
			t.Errorf("wrong headers or query: %v %s", r.Header, r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Add("Set-Cookie", "token=t2; Path=/; HttpOnly")
		w.Header().Add("Set-Cookie", "other=1")
		w.WriteHeader(401)
		io.WriteString(w, `{"error":"bad token"}`)
	}), 5*time.Second)
	resp := post(t, gw+"/v1/auth/sessions?session_id=s1", `{"a":1}`, map[string]string{"Cookie": "token=t1"})
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 401 || string(body) != `{"error":"bad token"}` || resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("got %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if got := resp.Header.Values("Set-Cookie"); len(got) != 2 || got[0] != "token=t2; Path=/; HttpOnly" {
		t.Errorf("got cookies %q", got)
	}
}

// Every failure must reach the node at most once.
func TestAuthFailuresAreNotRetried(t *testing.T) {
	for name, tc := range map[string]struct {
		node  http.HandlerFunc
		body  string
		want  int
		calls int32
	}{
		"node error is passed on": {func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }, `{}`, 503, 1},
		"node drops connection":   {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, `{}`, 502, 1},
		"node is too slow":        {func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, `{}`, 502, 1},
		"answer stalls midway": {func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "partial")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, `{}`, 502, 1},
		"body too large": {func(http.ResponseWriter, *http.Request) {}, strings.Repeat("x", maxAuthBody+1), 413, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			gw := startAuth(t, fakeNode(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				io.Copy(io.Discard, r.Body) // so the server notices a cancelled request
				tc.node(w, r)
			}), 200*time.Millisecond)
			resp := post(t, gw, tc.body, nil)
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.want || calls.Load() != tc.calls {
				t.Errorf("got %d after %d calls, want %d after %d", resp.StatusCode, calls.Load(), tc.want, tc.calls)
			}
			if strings.Contains(string(body), "partial") {
				t.Errorf("client got part of a broken answer: %q", body)
			}
		})
	}
	resp := post(t, startAuth(t, down, time.Second), `{}`, nil)
	if resp.StatusCode != 502 {
		t.Errorf("node down: got %d, want 502", resp.StatusCode)
	}
}
