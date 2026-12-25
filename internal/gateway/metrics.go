package gateway

import (
	"net/http"
	"strconv"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics holds the gateway's Prometheus metrics. Label values come only from
// the config and the route table, never from raw client input, so clients
// cannot create unbounded series.
type Metrics struct {
	reg       *prometheus.Registry
	inFlight  prometheus.Gauge
	requests  *prometheus.CounterVec
	duration  *prometheus.HistogramVec
	firstByte *prometheus.HistogramVec
	upstream  *prometheus.CounterVec
	broken    *prometheus.CounterVec
}

func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	f := promauto.With(reg)
	return &Metrics{
		reg: reg,
		inFlight: f.NewGauge(prometheus.GaugeOpts{
			Name: "gateway_requests_in_flight",
			Help: "Requests currently being served.",
		}),
		requests: f.NewCounterVec(prometheus.CounterOpts{
			Name: "gateway_requests_total",
			Help: "Finished requests. Code 499 means the client left before a response.",
		}, []string{"route", "model", "code"}),
		duration: f.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gateway_request_duration_seconds",
			Help:    "Total time of model requests, including streaming.",
			Buckets: []float64{.1, .25, .5, 1, 2.5, 5, 10, 20, 40, 80, 160, 320, 600},
		}, []string{"route", "model"}),
		firstByte: f.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gateway_time_to_first_byte_seconds",
			Help:    "Time until the first byte of a successful model response.",
			Buckets: []float64{.05, .1, .25, .5, 1, 2, 4, 8, 15, 30, 60, 120, 300},
		}, []string{"route", "model", "provider"}),
		upstream: f.NewCounterVec(prometheus.CounterOpts{
			Name: "gateway_upstream_attempts_total",
			Help: "Attempts per provider, including those that led to fallback. Code is the HTTP status, or \"error\" if there was no response.",
		}, []string{"provider", "model", "code"}),
		broken: f.NewCounterVec(prometheus.CounterOpts{
			Name: "gateway_broken_responses_total",
			Help: "Responses the provider cut off after they had started.",
		}, []string{"provider", "model"}),
	}
}

// Handler serves the metrics in Prometheus format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

// Attempt counts one try at a provider. resp is nil if there was no response.
func (m *Metrics) Attempt(provider, model string, resp *http.Response) {
	code := "error"
	if resp != nil {
		code = strconv.Itoa(resp.StatusCode)
	}
	m.upstream.WithLabelValues(provider, model, code).Inc()
}

// Broken counts a response that the provider cut off after it had started.
func (m *Metrics) Broken(provider, model string) {
	m.broken.WithLabelValues(provider, model).Inc()
}

// observe records a finished request.
func (m *Metrics) observe(route string, rec *recorder, seconds float64) {
	if route == "" {
		route = "unmatched"
	}
	status := rec.status
	if status == 0 {
		status = 499
	}
	m.requests.WithLabelValues(route, rec.model, strconv.Itoa(status)).Inc()
	if rec.model == "" {
		return
	}
	m.duration.WithLabelValues(route, rec.model).Observe(seconds)
	if rec.firstByte > 0 && status < 300 {
		m.firstByte.WithLabelValues(route, rec.model, rec.provider).Observe(rec.firstByte.Seconds())
	}
}
