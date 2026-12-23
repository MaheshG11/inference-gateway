package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"inference-gateway/internal/config"
)

func TestMetrics(t *testing.T) {
	broken := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "partial")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	limited := upstream(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) })
	m := NewMetrics()
	gw := startWith(t, m, map[string]config.Provider{
		"down":    {Type: config.OpenAI, BaseURL: "http://127.0.0.1:1"},
		"limited": {Type: config.OpenAI, BaseURL: limited},
		"broken":  {Type: config.OpenAI, BaseURL: broken},
	}, config.Target{Provider: "down", Model: "x"}, config.Target{Provider: "limited", Model: "x"}, config.Target{Provider: "broken", Model: "x"})

	io.ReadAll(post(t, gw+"/v1/chat/completions", `{"model":"m"}`, nil).Body)
	post(t, gw+"/v1/chat/completions", `{"model":"client-chosen"}`, nil)
	post(t, gw+"/client-chosen-path", ``, nil)

	want := []string{
		`gateway_requests_total{code="200",model="m",route="POST /v1/chat/completions"} 1`,
		`gateway_requests_total{code="404",model="",route="POST /v1/chat/completions"} 1`,
		`gateway_requests_total{code="404",model="",route="unmatched"} 1`,
		`gateway_upstream_attempts_total{code="error",model="m",provider="down"} 1`,
		`gateway_upstream_attempts_total{code="429",model="m",provider="limited"} 1`,
		`gateway_upstream_attempts_total{code="200",model="m",provider="broken"} 1`,
		`gateway_broken_responses_total{model="m",provider="broken"} 1`,
		`gateway_request_duration_seconds_count{model="m",route="POST /v1/chat/completions"} 1`,
		`gateway_time_to_first_byte_seconds_count{model="m",provider="broken",route="POST /v1/chat/completions"} 1`,
		`gateway_requests_in_flight 0`,
	}
	// Requests are recorded just after the client sees the response end.
	var out string
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		rec := httptest.NewRecorder()
		m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
		out = rec.Body.String()
		missing := false
		for _, line := range want {
			missing = missing || !strings.Contains(out, line+"\n")
		}
		if !missing {
			break
		}
	}
	for _, line := range want {
		if !strings.Contains(out, line+"\n") {
			t.Errorf("missing %s", line)
		}
	}
	if strings.Contains(out, "client-chosen") {
		t.Error("client input leaked into labels")
	}
}
