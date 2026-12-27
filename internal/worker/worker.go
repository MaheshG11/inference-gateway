// Package worker sends requests to one model server.
package worker

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
)

// Worker is one model server. It is safe for concurrent use.
type Worker struct {
	name    string
	slots   int
	base    *url.URL
	client  *http.Client
	headers []string // request headers that are forwarded
}

// New returns a worker for the server at baseURL that can process slots
// requests at the same time. The client is shared, so workers can reuse one
// connection pool. extraHeaders are request headers to forward besides
// forwardHeaders, for a worker that needs them.
func New(name, baseURL string, slots int, client *http.Client, extraHeaders ...string) (*Worker, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("worker %q: base URL must be an http(s) URL", name)
	}
	if slots <= 0 {
		return nil, fmt.Errorf("worker %q: slots must be positive", name)
	}
	if client == nil {
		return nil, errors.New("worker: client is required")
	}
	headers := slices.Concat(forwardHeaders, extraHeaders)
	return &Worker{name: name, slots: slots, base: u, client: client, headers: headers}, nil
}

func (w *Worker) Name() string { return w.name }

// Slots is how many requests the worker can process at the same time. The
// balancer enforces it, not Process.
func (w *Worker) Slots() int { return w.slots }

// Only these headers are forwarded by default, so client credentials do not
// reach a worker unless New is told to forward them.
var forwardHeaders = []string{"Content-Type", "Accept", "Anthropic-Version", "Anthropic-Beta"}

// Process sends the gateway's incoming request r to this worker, keeping its
// method, path, query and body. It returns once the response headers arrive;
// the caller reads the body, which may be a stream, and must close it.
// Cancelling r's context stops the worker's request too.
func (w *Worker) Process(r *http.Request) (*http.Response, error) {
	u := w.base.JoinPath(r.URL.EscapedPath())
	u.RawQuery = r.URL.RawQuery
	req, err := http.NewRequestWithContext(r.Context(), r.Method, u.String(), r.Body)
	if err != nil {
		return nil, fmt.Errorf("worker %q: %w", w.name, err)
	}
	req.ContentLength = r.ContentLength
	for _, h := range w.headers {
		if v := r.Header.Values(h); len(v) > 0 {
			req.Header[h] = v
		}
	}
	resp, err := w.client.Do(req)
	if err != nil {
		// Drop the URL from the error: its query can hold a session ID, and
		// callers log this.
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return nil, fmt.Errorf("worker %q: %w", w.name, err)
	}
	return resp, nil
}
