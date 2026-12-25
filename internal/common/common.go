// Package common holds HTTP helpers shared by the services.
package common

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"inference-gateway/internal/config"
)

// NewClient returns an HTTP client for calling other services. Create one and
// share it, so connections are reused. headerTimeout limits the wait for a response to start, not
// how long a stream may run.
func NewClient(headerTimeout time.Duration) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = headerTimeout
	tr.MaxIdleConnsPerHost = 100
	tr.DisableCompression = true // compression can delay streamed events
	return &http.Client{
		Transport: tr,
		// Never follow redirects: that could send requests to other servers.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// WriteJSON sends v as the response.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// WriteError reports an error in the shape the caller's SDK expects.
func WriteError(w http.ResponseWriter, format string, status int, typ, msg string) {
	body := map[string]any{"error": map[string]any{"type": typ, "message": msg}}
	if format == config.Anthropic {
		body["type"] = "error"
	}
	WriteJSON(w, status, body)
}

// Retryable reports whether a response with this status is worth another try.
func Retryable(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}

// Connection-level headers, plus cookies, which belong to the gateway's own
// connection to the provider.
var skipHeaders = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true,
	"Trailer": true, "Transfer-Encoding": true, "Upgrade": true, "Set-Cookie": true,
}

// CopyHeader sends resp's status and headers to the client.
func CopyHeader(w http.ResponseWriter, resp *http.Response) {
	for k, v := range resp.Header {
		if !skipHeaders[k] {
			w.Header()[k] = v
		}
	}
	w.WriteHeader(resp.StatusCode)
}

// Relay copies the node response, flushing each chunk so server-sent
// events reach the client as they arrive. It returns an error only if reading
// from the node fails.
func Relay(w http.ResponseWriter, resp *http.Response) error {
	defer resp.Body.Close()
	stream := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
	if stream {
		resp.Header.Set("X-Accel-Buffering", "no") // stop nginx buffering
	}
	CopyHeader(w, resp)

	rc := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return nil // client went away
			}
			if stream {
				rc.Flush()
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
