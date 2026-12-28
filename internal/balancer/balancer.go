// Package balancer decides which worker serves a request, makes requests wait
// while every worker is busy, and forwards them. It starts no goroutines: all work happens in
// the goroutines that call Acquire and release.
package balancer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"

	"inference-gateway/internal/config"
	"inference-gateway/internal/gateway"
	"inference-gateway/internal/worker"
)

// ErrFull means every worker is busy and too many requests are waiting.
var ErrFull = errors.New("balancer: too many waiting requests")

// Balancer is safe for concurrent use.
type Balancer struct {
	name    string
	log     *slog.Logger
	metrics *gateway.Metrics
	free    chan *worker.Worker // one entry per free slot; the front is used next
	waiting chan struct{}       // one entry per waiting request, to limit them
}

type Options struct {
	Name       string // used in logs and metrics
	Workers    []*worker.Worker
	MaxWaiting int // how many requests may wait while every worker is busy
	Log        *slog.Logger
	Metrics    *gateway.Metrics
}

func New(o Options) (*Balancer, error) {
	if len(o.Workers) == 0 {
		return nil, errors.New("balancer: at least one worker is required")
	}
	if o.MaxWaiting < 0 {
		return nil, errors.New("balancer: MaxWaiting must not be negative")
	}
	if o.Log == nil || o.Metrics == nil {
		return nil, errors.New("balancer: Log and Metrics are required")
	}
	total, most := 0, 0
	for _, w := range o.Workers {
		total += w.Slots()
		most = max(most, w.Slots())
	}
	b := &Balancer{
		name:    o.Name,
		log:     o.Log,
		metrics: o.Metrics,
		free:    make(chan *worker.Worker, total), // room for every slot, so release never blocks
		waiting: make(chan struct{}, o.MaxWaiting),
	}
	// Add one slot of each worker per round (a b c, a b c, ...), so the first
	// requests are spread out instead of all going to the first worker.
	for round := range most {
		for _, w := range o.Workers {
			if round < w.Slots() {
				b.free <- w
			}
		}
	}
	return b, nil
}

// NewFromPool creates a worker for each node of p and returns a balancer over
// them. The workers share client. extraHeaders is passed on to worker.New.
func NewFromPool(name string, p config.Pool, client *http.Client, log *slog.Logger, m *gateway.Metrics, extraHeaders ...string) (*Balancer, error) {
	var workers []*worker.Worker
	for _, n := range p.Nodes {
		w, err := worker.New(n.Name, n.URL, n.Slots, client, extraHeaders...)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		workers = append(workers, w)
	}
	return New(Options{Name: name, Workers: workers, MaxWaiting: p.MaxWaiting, Log: log, Metrics: m})
}

// Acquire takes a slot on the next free worker and returns it.
// If none is free it waits until ctx is done. The caller must call release when
// finished; calling it again does nothing.
func (b *Balancer) Acquire(ctx context.Context) (w *worker.Worker, release func(), err error) {
	w, err = b.takeFree(ctx)
	if err != nil {
		return nil, nil, err
	}
	return w, sync.OnceFunc(func() { b.free <- w }), nil
}

// takeFree takes the worker at the front of the channel, waiting if it is empty.
func (b *Balancer) takeFree(ctx context.Context) (*worker.Worker, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case w := <-b.free:
		return w, nil
	default: // every worker is busy
	}

	select {
	case b.waiting <- struct{}{}:
		defer func() { <-b.waiting }()
	default:
		return nil, ErrFull
	}

	select {
	case w := <-b.free:
		return w, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
