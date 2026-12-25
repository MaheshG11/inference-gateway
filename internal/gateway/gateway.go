// Package gateway implements the HTTP API: authentication, model routing and
// fallback, and pass-through proxying to upstream providers.
package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"inference-gateway/internal/config"
)

type Gateway struct {
	cfg     *config.Config
	log     *slog.Logger
	metrics *Metrics
	client  *http.Client
	keys    [][sha256.Size]byte
}

// Run serves the gateway, and its metrics if enabled, until ctx is cancelled
// or a server fails. On cancellation it drains requests before returning.
func Run(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	if len(cfg.ClientKeys) == 0 {
		log.Warn("GATEWAY_API_KEYS is not set; accepting unauthenticated local requests")
	}
	metrics := NewMetrics()
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           New(cfg, log, metrics),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// No WriteTimeout: it would cut off long streams.
	}

	errc := make(chan error, 2)
	if cfg.MetricsListen != "" {
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", metrics.Handler())
		msrv := &http.Server{Addr: cfg.MetricsListen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() { errc <- msrv.ListenAndServe() }()
		defer msrv.Close() // stays up while requests drain
		log.Info("serving metrics", "addr", cfg.MetricsListen)
	}
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("listening", "addr", cfg.Listen, "models", len(cfg.Models))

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

// New returns the gateway's HTTP handler.
func New(cfg *config.Config, log *slog.Logger, m *Metrics) http.Handler {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = cfg.ResponseHeaderTimeout()
	tr.MaxIdleConnsPerHost = 100
	tr.DisableCompression = true // compression can delay streamed events

	g := &Gateway{
		cfg:     cfg,
		log:     log,
		metrics: m,
		client: &http.Client{
			Transport: tr,
			// Never follow redirects: that could send provider keys elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	for _, k := range cfg.ClientKeys {
		g.keys = append(g.keys, sha256.Sum256([]byte(k)))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("ok\n"))
	})
	mux.Handle("GET /v1/models", g.auth(config.OpenAI, g.listModels))
	mux.Handle("POST /v1/chat/completions", g.auth(config.OpenAI, g.proxy(config.OpenAI, "/chat/completions")))
	mux.Handle("POST /v1/messages", g.auth(config.Anthropic, g.proxy(config.Anthropic, "/v1/messages")))
	mux.Handle("POST /v1/messages/count_tokens", g.auth(config.Anthropic, g.proxy(config.Anthropic, "/v1/messages/count_tokens")))
	return g.record(mux)
}

// auth accepts a client key as a bearer token or in x-api-key, so both
// OpenAI and Anthropic SDKs work unmodified.
func (g *Gateway) auth(format string, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(g.keys) > 0 {
			key := r.Header.Get("X-Api-Key")
			if scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
				key = tok
			}
			sum := sha256.Sum256([]byte(key))
			ok := 0
			for _, k := range g.keys {
				ok |= subtle.ConstantTimeCompare(sum[:], k[:])
			}
			if ok != 1 {
				writeError(w, format, http.StatusUnauthorized, "authentication_error", "invalid gateway API key")
				return
			}
		}
		next(w, r)
	})
}

func (g *Gateway) listModels(w http.ResponseWriter, _ *http.Request) {
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	}
	data := []model{}
	for _, name := range slices.Sorted(maps.Keys(g.cfg.Models)) {
		data = append(data, model{ID: name, Object: "model", OwnedBy: g.cfg.Models[name][0].Provider})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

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

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// writeError reports a gateway error in the shape the caller's SDK expects.
func writeError(w http.ResponseWriter, format string, status int, typ, msg string) {
	body := map[string]any{"error": map[string]any{"type": typ, "message": msg}}
	if format == config.Anthropic {
		body["type"] = "error"
	}
	writeJSON(w, status, body)
}
