package balancer

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"inference-gateway/internal/common"
)

const (
	askTimeout = 10 * time.Second // for one attempt, without the wait for a slot
	maxAnswer  = 4 << 10
)

// Ask sends the gateway's own question to a free worker and returns the answer,
// instead of passing it on to a client. It takes a slot and is retried like any
// other request. r must have no body, and its answer must be short.
func (b *Balancer) Ask(r *http.Request) (status int, answer []byte, err error) {
	for range maxAttempts {
		status, answer, err = b.askOnce(r)
		if errors.Is(err, ErrFull) || r.Context().Err() != nil {
			return 0, nil, err
		}
		if err == nil && !common.Retryable(status) {
			return status, answer, nil
		}
	}
	return status, answer, err
}

func (b *Balancer) askOnce(r *http.Request) (status int, answer []byte, err error) {
	node, release, err := b.Acquire(r.Context())
	if err != nil {
		return 0, nil, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(r.Context(), askTimeout)
	defer cancel()

	resp, err := node.Process(r.WithContext(ctx))
	if r.Context().Err() != nil { // client went away
		if err == nil {
			resp.Body.Close()
		}
		return 0, nil, r.Context().Err()
	}
	b.metrics.Attempt(node.Name(), b.name, resp)
	if err == nil {
		defer resp.Body.Close()
		status = resp.StatusCode
		answer, err = io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	}
	if err != nil || common.Retryable(status) {
		b.log.Warn("node failed", "pool", b.name, "node", node.Name(), "status", status, "error", err)
	}
	return status, answer, err
}
