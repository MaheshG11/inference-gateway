package balancer

import (
	"bytes"
	"errors"
	"io"
	"net/http"

	"inference-gateway/internal/common"
	"inference-gateway/internal/gateway"
)

// maxAttempts is how many times a request is tried before giving up.
const maxAttempts = 3

// Forward sends the request to a free worker, reads the whole answer and then
// sends it to the client. The client sees nothing until the answer is complete,
// so an answer that breaks off can still be tried again.
// body replaces r.Body, and format decides what errors look like.
func (b *Balancer) Forward(w http.ResponseWriter, r *http.Request, body []byte, format string) {
	b.forward(w, r, body, format, false)
}

// ForwardStream is like Forward but passes the answer on piece by piece as it
// arrives. Once it has started it cannot be tried again.
func (b *Balancer) ForwardStream(w http.ResponseWriter, r *http.Request, body []byte, format string) {
	b.forward(w, r, body, format, true)
}

func (b *Balancer) forward(w http.ResponseWriter, r *http.Request, body []byte, format string, stream bool) {
	r.ContentLength = int64(len(body))
	for i := 1; i <= maxAttempts; i++ {
		r.Body = io.NopCloser(bytes.NewReader(body))
		if b.try(w, r, format, stream, i == maxAttempts) {
			return
		}
	}
}

// try makes one attempt and reports whether the request is finished. If it is
// not, nothing has been sent to the client yet. The last attempt always
// finishes it.
func (b *Balancer) try(w http.ResponseWriter, r *http.Request, format string, stream, last bool) (done bool) {
	node, release, err := b.Acquire(r.Context())
	if errors.Is(err, ErrFull) {
		w.Header().Set("Retry-After", "1")
		common.WriteError(w, format, http.StatusServiceUnavailable, "overloaded_error", "all nodes are busy, try again later")
		return true
	}
	if err != nil { // client went away while waiting
		return true
	}
	defer release()
	gateway.Label(w, b.name, node.Name())
	log := b.log.With("pool", b.name, "node", node.Name())

	resp, err := node.Process(r)
	if err == nil {
		defer resp.Body.Close()
	}
	if r.Context().Err() != nil { // client went away
		return true
	}
	b.metrics.Attempt(node.Name(), b.name, resp)
	if err == nil && common.Retryable(resp.StatusCode) && !last {
		log.Warn("node failed", "status", resp.StatusCode)
		return false
	}
	if err == nil && !stream {
		// Nothing reaches the client until the answer is complete.
		var answer []byte
		answer, err = io.ReadAll(resp.Body)
		if err == nil {
			release() // the node is done; do not hold it for a slow client
			common.CopyHeader(w, resp)
			w.Write(answer)
			return true
		}
		if r.Context().Err() != nil { // client went away
			return true
		}
		b.metrics.Broken(node.Name(), b.name) // err is handled below
	}
	if err != nil {
		log.Warn("node failed", "error", err)
		if last {
			common.WriteError(w, format, http.StatusBadGateway, "api_error", "node request failed")
		}
		return last
	}

	if err := common.Relay(w, resp); err != nil && r.Context().Err() == nil {
		b.metrics.Broken(node.Name(), b.name)
		log.Warn("node response broke off", "error", err)
		// The status is already sent; drop the connection so the client sees a
		// broken response rather than a complete-looking one.
		panic(http.ErrAbortHandler)
	}
	return true
}
