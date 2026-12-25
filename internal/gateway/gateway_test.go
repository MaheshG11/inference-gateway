package gateway

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"inference-gateway/internal/config"
)

func TestMeasuresAnyRoute(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /custom", func(w http.ResponseWriter, _ *http.Request) {
		Label(w, "m", "p")
		w.WriteHeader(http.StatusTeapot)
	})
	m := NewMetrics()
	g := New(&config.Config{}, slog.New(slog.DiscardHandler), m, mux)
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, httptest.NewRequest("GET", "/custom", nil))
	if rec.Code != http.StatusTeapot || rec.Header().Get("X-Gateway-Request-Id") == "" {
		t.Errorf("got %d, headers %v", rec.Code, rec.Header())
	}
	out := httptest.NewRecorder()
	m.Handler().ServeHTTP(out, httptest.NewRequest("GET", "/metrics", nil))
	if want := `gateway_requests_total{code="418",model="m",route="GET /custom"} 1`; !strings.Contains(out.Body.String(), want) {
		t.Errorf("missing %s", want)
	}
}

func TestRunStopsWhenCancelled(t *testing.T) {
	g := New(&config.Config{Listen: "127.0.0.1:0", MetricsListen: "127.0.0.1:0"},
		slog.New(slog.DiscardHandler), NewMetrics(), http.NewServeMux())
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("Run did not return")
	}
}
