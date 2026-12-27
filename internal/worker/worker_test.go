package worker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// start runs a gateway-like server that passes every request to a worker whose
// model server is upstream, so Process gets a real incoming request.
func start(t *testing.T, upstream http.HandlerFunc) string {
	t.Helper()
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	w, err := New("w", up.URL+"/base", 1, up.Client())
	if err != nil {
		t.Fatal(err)
	}
	gw := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		resp, err := w.Process(r)
		if err != nil {
			http.Error(rw, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		rw.WriteHeader(resp.StatusCode)
		io.Copy(rw, resp.Body)
	}))
	t.Cleanup(gw.Close)
	return gw.URL
}

func TestProcessForwardsRequest(t *testing.T) {
	gw := start(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if got := r.Method + " " + r.URL.String() + " " + string(body); got != `POST /base/v1/messages?beta=true {"model":"m"}` {
			t.Errorf("worker got %s", got)
		}
		if r.ContentLength != int64(len(body)) {
			t.Errorf("content length %d, want %d", r.ContentLength, len(body))
		}
		if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Anthropic-Version") != "v" {
			t.Errorf("missing headers: %v", r.Header)
		}
		for _, h := range []string{"Authorization", "X-Api-Key", "Cookie"} {
			if r.Header.Get(h) != "" {
				t.Errorf("client's %s reached the worker", h)
			}
		}
		w.WriteHeader(http.StatusTeapot)
		io.WriteString(w, "answer")
	})
	req, _ := http.NewRequest("POST", gw+"/v1/messages?beta=true", strings.NewReader(`{"model":"m"}`))
	for k, v := range map[string]string{"Content-Type": "application/json", "Anthropic-Version": "v",
		"Authorization": "Bearer client", "X-Api-Key": "client", "Cookie": "a=b"} {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusTeapot || string(body) != "answer" {
		t.Errorf("got %d %q", resp.StatusCode, body)
	}
}

func TestProcessReturnsBeforeBodyEndsAndStopsOnCancel(t *testing.T) {
	stopped := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		<-r.Context().Done() // the stream stays open until the gateway cancels
		close(stopped)
	}))
	defer up.Close()
	w, err := New("w", up.URL, 1, up.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	resp, err := w.Process(httptest.NewRequestWithContext(ctx, "GET", "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || string(buf) != "first" {
		t.Fatalf("got %q, %v", buf, err)
	}
	cancel()
	if _, err := resp.Body.Read(buf); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled", err)
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Error("worker kept running after cancel")
	}
}

func TestProcessReportsUnreachableWorker(t *testing.T) {
	w, err := New("gpu-1", "http://127.0.0.1:1", 1, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.Process(httptest.NewRequest("GET", "/?session_id=s1", nil))
	if err == nil || !strings.Contains(err.Error(), "gpu-1") || strings.Contains(err.Error(), "s1") {
		t.Errorf("got %v, want an error naming the worker but not the session", err)
	}
}

func TestNewRejectsBadInput(t *testing.T) {
	for name, tc := range map[string]struct {
		url    string
		slots  int
		client *http.Client
	}{
		"bad url":   {"localhost:8000", 1, http.DefaultClient},
		"no slots":  {"http://localhost", 0, http.DefaultClient},
		"no client": {"http://localhost", 1, nil},
	} {
		if _, err := New("w", tc.url, tc.slots, tc.client); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
