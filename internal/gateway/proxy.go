package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"inference-gateway/internal/config"
)

// proxy forwards requests to providers speaking the given format, trying the
// model's targets in order until one gives a non-retryable response.
func (g *Gateway) proxy(format, path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, g.cfg.MaxBodyBytes))
		if err != nil {
			status, msg := http.StatusBadRequest, "could not read request body"
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				status, msg = http.StatusRequestEntityTooLarge, "request body too large"
			}
			writeError(w, format, status, "invalid_request_error", msg)
			return
		}

		// Only the top level is decoded; everything but "model" is passed
		// through, so provider features need no gateway changes.
		var fields map[string]json.RawMessage
		var model string
		if json.Unmarshal(body, &fields) != nil || json.Unmarshal(fields["model"], &model) != nil || model == "" {
			writeError(w, format, http.StatusBadRequest, "invalid_request_error", `body must be a JSON object with a "model" string`)
			return
		}
		targets, ok := g.cfg.Models[model]
		if !ok {
			writeError(w, format, http.StatusNotFound, "not_found_error", fmt.Sprintf("unknown model %q", model))
			return
		}
		if g.cfg.Providers[targets[0].Provider].Type != format {
			writeError(w, format, http.StatusBadRequest, "invalid_request_error",
				fmt.Sprintf("model %q is not available on %s", model, r.URL.Path))
			return
		}

		rec, _ := w.(*recorder)
		if rec != nil {
			rec.model = model
		}
		for i, t := range targets {
			if rec != nil {
				rec.provider = t.Provider
			}
			resp, err := g.send(r, format, path, t, model, body, fields)
			if r.Context().Err() != nil { // client went away
				if err == nil {
					resp.Body.Close()
				}
				return
			}
			g.metrics.attempt(t.Provider, model, resp)
			last := i == len(targets)-1
			if err != nil {
				g.log.Warn("upstream failed", "provider", t.Provider, "model", t.Model, "error", err)
				if last {
					writeError(w, format, http.StatusBadGateway, "api_error", "upstream request failed")
					return
				}
				continue
			}
			if retryable(resp.StatusCode) && !last {
				g.log.Warn("upstream failed", "provider", t.Provider, "model", t.Model, "status", resp.StatusCode)
				resp.Body.Close()
				continue
			}
			if err := relay(w, resp); err != nil && r.Context().Err() == nil {
				g.metrics.broken.WithLabelValues(t.Provider, model).Inc()
				g.log.Warn("upstream response broke off", "provider", t.Provider, "model", t.Model, "error", err)
				// The status is already sent; drop the connection so the client
				// sees a broken response rather than a complete-looking one.
				panic(http.ErrAbortHandler)
			}
			return
		}
	}
}

func retryable(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}

func (g *Gateway) send(r *http.Request, format, path string, t config.Target, model string, body []byte, fields map[string]json.RawMessage) (*http.Response, error) {
	if t.Model != model {
		var err error
		if body, err = withModel(fields, t.Model); err != nil {
			return nil, err
		}
	}
	p := g.cfg.Providers[t.Provider]
	url := p.BaseURL + path
	if r.URL.RawQuery != "" {
		url += "?" + r.URL.RawQuery
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	// Forward an allowlist, so client credentials never reach a provider.
	req.Header.Set("Content-Type", "application/json")
	if v := r.Header.Get("Accept"); v != "" {
		req.Header.Set("Accept", v)
	}
	if format == config.Anthropic {
		for _, h := range []string{"Anthropic-Version", "Anthropic-Beta"} {
			if v := r.Header.Values(h); len(v) > 0 {
				req.Header[h] = v
			}
		}
	}
	if p.APIKey != "" {
		if format == config.Anthropic {
			req.Header.Set("X-Api-Key", p.APIKey)
		} else {
			req.Header.Set("Authorization", "Bearer "+p.APIKey)
		}
	}
	return g.client.Do(req)
}

// withModel re-encodes the request with a different model name.
func withModel(fields map[string]json.RawMessage, model string) ([]byte, error) {
	name, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}
	out := make(map[string]json.RawMessage, len(fields))
	for k, v := range fields {
		out[k] = v
	}
	out["model"] = name
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err = enc.Encode(out)
	return buf.Bytes(), err
}

// Connection-level headers, plus cookies, which belong to the gateway's own
// connection to the provider.
var skipHeaders = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true,
	"Trailer": true, "Transfer-Encoding": true, "Upgrade": true, "Set-Cookie": true,
}

// relay copies the upstream response, flushing each chunk so server-sent
// events reach the client as they arrive. It returns an error only if reading
// from the upstream fails.
func relay(w http.ResponseWriter, resp *http.Response) error {
	defer resp.Body.Close()
	for k, v := range resp.Header {
		if !skipHeaders[k] {
			w.Header()[k] = v
		}
	}
	stream := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
	if stream {
		w.Header().Set("X-Accel-Buffering", "no") // stop nginx buffering
	}
	w.WriteHeader(resp.StatusCode)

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
