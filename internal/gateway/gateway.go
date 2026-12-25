// Package gateway serves HTTP routes with request logging, metrics and graceful
// shutdown. It does not know what the routes do.
package gateway

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"inference-gateway/internal/config"
)

type Gateway struct {
	cfg     *config.Config
	log     *slog.Logger
	metrics *Metrics
	handler http.Handler // the caller's mux, wrapped in record
}

// Run serves the gateway, and its metrics if enabled, until ctx is cancelled
// or a server fails. On cancellation it drains requests before returning.
func (g *Gateway) Run(ctx context.Context) error {
	cfg, log := g.cfg, g.log
	if len(cfg.ClientKeys) == 0 {
		log.Warn("GATEWAY_API_KEYS is not set; accepting unauthenticated local requests")
	}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           g,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// No WriteTimeout: it would cut off long streams.
	}

	errc := make(chan error, 2)
	if cfg.MetricsListen != "" {
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", g.metrics.Handler())
		msrv := &http.Server{Addr: cfg.MetricsListen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() { errc <- msrv.ListenAndServe() }()
		defer msrv.Close() // stays up while requests drain
		log.Info("serving metrics", "addr", cfg.MetricsListen)
	}
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("listening", "addr", cfg.Listen)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down, draining requests")
	sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		return errors.Join(err, srv.Close())
	}
	return nil
}

// New returns a gateway that serves the routes on mux. The caller registers
// them before serving. Every route is logged and measured.
func New(cfg *config.Config, log *slog.Logger, m *Metrics, mux *http.ServeMux) *Gateway {
	g := &Gateway{cfg: cfg, log: log, metrics: m}
	g.handler = g.record(mux)
	return g
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) { g.handler.ServeHTTP(w, r) }

// recorder captures what the request log needs.
type recorder struct {
	http.ResponseWriter
	start                  time.Time
	firstByte              time.Duration // from start; zero until something is written
	status                 int
	bytes                  int64
	model, provider, reqID string
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.firstByte == 0 {
		r.firstByte = time.Since(r.start)
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the underlying Flusher.
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Label adds the model and provider serving a request to its log line and
// metrics. Both must come from the config, never from raw client input. It does
// nothing if w was not created by a Gateway.
func Label(w http.ResponseWriter, model, provider string) {
	if rec, ok := w.(*recorder); ok {
		rec.model, rec.provider = model, provider
	}
}

// record logs and measures every request.
func (g *Gateway) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &recorder{ResponseWriter: w, start: time.Now(), reqID: rand.Text()}
		w.Header().Set("X-Gateway-Request-Id", rec.reqID)
		g.metrics.inFlight.Inc()
		// Deferred so aborted streams are recorded too. Prompts, completions
		// and keys are never logged.
		defer func() {
			elapsed := time.Since(rec.start)
			g.metrics.inFlight.Dec()
			g.metrics.observe(r.Pattern, rec, elapsed.Seconds())
			g.log.Info("request",
				"id", rec.reqID, "method", r.Method, "path", r.URL.Path,
				"model", rec.model, "provider", rec.provider,
				"status", rec.status, "bytes", rec.bytes,
				"duration_ms", elapsed.Milliseconds())
		}()
		next.ServeHTTP(rec, r)
	})
}
