package balancer

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"inference-gateway/internal/config"
	"inference-gateway/internal/gateway"
	"inference-gateway/internal/worker"
)

func testWorker(t *testing.T, name string, slots int) *worker.Worker {
	t.Helper()
	w, err := worker.New(name, "http://worker.invalid", slots, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func options(maxWaiting int, workers ...*worker.Worker) Options {
	return Options{Name: "test", Workers: workers, MaxWaiting: maxWaiting, Log: slog.New(slog.DiscardHandler), Metrics: gateway.NewMetrics()}
}

func newBalancer(t *testing.T, maxWaiting int, workers ...*worker.Worker) *Balancer {
	t.Helper()
	b, err := New(options(maxWaiting, workers...))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func acquire(t *testing.T, b *Balancer) (string, func()) {
	t.Helper()
	// The timeout turns a lost slot into a failure instead of a hang.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	w, release, err := b.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return w.Name(), release
}

func TestSlotsAreSpreadAcrossWorkers(t *testing.T) {
	b := newBalancer(t, 0, testWorker(t, "a", 1), testWorker(t, "b", 3), testWorker(t, "c", 2))
	var got []string
	for range 6 {
		name, _ := acquire(t, b)
		got = append(got, name)
	}
	if want := []string{"a", "b", "c", "b", "c", "b"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if _, _, err := b.Acquire(t.Context()); !errors.Is(err, ErrFull) {
		t.Errorf("got %v, want ErrFull", err)
	}
}

func TestWaitersAreServedInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBalancer(t, 10, testWorker(t, "a", 1))
		_, release := acquire(t, b)
		var got []int // safe: only the holder of the single slot appends
		for i := range 10 {
			go func() {
				_, release, err := b.Acquire(t.Context())
				if err != nil {
					t.Error(err)
					return
				}
				got = append(got, i)
				release()
			}()
			synctest.Wait() // request i is now in line
		}
		release()
		synctest.Wait()
		if want := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}; !slices.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})
}

func TestCancelWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBalancer(t, 1, testWorker(t, "a", 1))
		_, release := acquire(t, b)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, _, err := b.Acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v, want DeadlineExceeded", err)
		}
		release()
		acquire(t, b) // fails if the slot went to the request that left
	})
}

func TestReleasedWorkerGoesToTheBack(t *testing.T) {
	b := newBalancer(t, 0, testWorker(t, "a", 1), testWorker(t, "b", 1), testWorker(t, "c", 1))
	var got []string
	for range 6 {
		name, release := acquire(t, b)
		got = append(got, name)
		release()
	}
	if want := []string{"a", "b", "c", "a", "b", "c"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestReleaseTwiceFreesOneSlot(t *testing.T) {
	b := newBalancer(t, 0, testWorker(t, "a", 2))
	_, release := acquire(t, b)
	acquire(t, b)
	release()
	release()
	acquire(t, b)
	if _, _, err := b.Acquire(t.Context()); !errors.Is(err, ErrFull) {
		t.Errorf("got %v, want ErrFull", err)
	}
}

func TestConcurrentUse(t *testing.T) {
	b := newBalancer(t, 1000, testWorker(t, "a", 2), testWorker(t, "b", 3))
	var active, served atomic.Int64
	var wg sync.WaitGroup
	for i := range 1000 {
		wg.Go(func() {
			ctx := t.Context()
			if i%3 == 0 { // some clients give up while waiting
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Duration(i)*10*time.Microsecond)
				defer cancel()
			}
			_, release, err := b.Acquire(ctx)
			if err != nil {
				return
			}
			defer release()
			if n := active.Add(1); n > 5 {
				t.Errorf("%d requests active, limit is 5", n)
			}
			time.Sleep(50 * time.Microsecond)
			active.Add(-1)
			served.Add(1)
		})
	}
	wg.Wait()
	if served.Load() < 666 {
		t.Errorf("served %d, want at least the 666 that never give up", served.Load())
	}
	if n := len(b.free); n != 5 {
		t.Errorf("%d slots free at the end, want 5", n)
	}
	if n := len(b.waiting); n != 0 {
		t.Errorf("%d requests still counted as waiting", n)
	}
}

func TestNewRejectsBadInput(t *testing.T) {
	for name, tc := range map[string]struct {
		workers    []*worker.Worker
		maxWaiting int
	}{
		"no workers":       {nil, 1},
		"negative waiting": {[]*worker.Worker{testWorker(t, "a", 1)}, -1},
	} {
		if _, err := New(options(tc.maxWaiting, tc.workers...)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestNewFromPoolNamesBadNode(t *testing.T) {
	p := config.Pool{Nodes: []config.Node{{Name: "ok", URL: "http://h", Slots: 1}, {Name: "bad", URL: "h:1", Slots: 1}}}
	_, err := NewFromPool("chat", p, http.DefaultClient, slog.New(slog.DiscardHandler), gateway.NewMetrics())
	if err == nil || !strings.Contains(err.Error(), `chat: worker "bad"`) {
		t.Errorf("got %v, want an error naming the pool and node", err)
	}
}

func TestAsk(t *testing.T) {
	node := func(status int, body string) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			io.WriteString(w, body)
		}))
		t.Cleanup(s.Close)
		return s
	}
	bad, good, missing := node(503, "").URL, node(200, "yes").URL, node(404, "").URL
	const down = "http://127.0.0.1:1"
	for name, tc := range map[string]struct {
		urls   []string
		status int
		answer string
		fails  bool
	}{
		"third works":       {[]string{down, bad, good}, 200, "yes", false},
		"404 is an answer":  {[]string{missing, good}, 404, "", false},
		"always bad status": {[]string{bad}, 503, "", false},
		"always down":       {[]string{down}, 0, "", true},
	} {
		p := config.Pool{}
		for i, u := range tc.urls {
			p.Nodes = append(p.Nodes, config.Node{Name: string(rune('a' + i)), URL: u, Slots: 1})
		}
		b, err := NewFromPool("chat", p, http.DefaultClient, slog.New(slog.DiscardHandler), gateway.NewMetrics())
		if err != nil {
			t.Fatal(err)
		}
		ask := func(ctx context.Context) (int, []byte, error) {
			req, _ := http.NewRequestWithContext(ctx, "GET", "/x", nil)
			return b.Ask(req)
		}
		status, answer, err := ask(t.Context())
		if status != tc.status || string(answer) != tc.answer || (err != nil) != tc.fails {
			t.Errorf("%s: got %d %q %v", name, status, answer, err)
		}
		if len(b.free) != len(tc.urls) {
			t.Errorf("%s: %d of %d slots are free again", name, len(b.free), len(tc.urls))
		}
		for range tc.urls { // take every slot
			_, release, _ := b.Acquire(t.Context())
			defer release()
		}
		if _, _, err := ask(t.Context()); !errors.Is(err, ErrFull) {
			t.Errorf("%s: busy: got %v, want ErrFull", name, err)
		}
	}
}
