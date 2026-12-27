package session

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"inference-gateway/internal/worker"
)

// authNode answers session checks in memory. Without a network, synctest can
// run the tests on a fake clock.
type authNode struct {
	status map[string]int // by token; 401 if missing
	delay  time.Duration
	down   bool
	calls  int
}

func (n *authNode) RoundTrip(r *http.Request) (*http.Response, error) {
	n.calls++
	time.Sleep(n.delay)
	if n.down {
		return nil, errors.New("connection refused")
	}
	rec := httptest.NewRecorder()
	cookie, err := r.Cookie(CookieName)
	if err != nil || r.Method != "GET" || r.URL.Path != "/v1/auth/verify" || r.URL.Query().Get("session_id") != "s 1&x" {
		rec.WriteHeader(http.StatusBadRequest)
	} else if status := n.status[cookie.Value]; status != 0 {
		rec.WriteHeader(status)
	} else {
		rec.WriteHeader(http.StatusUnauthorized)
	}
	return rec.Result(), nil
}

func newChecker(t *testing.T, rt http.RoundTripper) *Checker {
	t.Helper()
	node, err := worker.New("auth", "http://auth.invalid", 1, &http.Client{Transport: rt}, "Cookie")
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(node, 0.001, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// check calls Check for one session and also verifies how many times the auth
// node has been asked in total.
func check(t *testing.T, c *Checker, n *authNode, token string, want error, calls int) {
	t.Helper()
	if err := c.Check(t.Context(), "s 1&x", token); !errors.Is(err, want) || n.calls != calls {
		t.Errorf("got %v after %d calls, want %v after %d", err, n.calls, want, calls)
	}
}

func TestApprovalIsRememberedUntilItExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &authNode{status: map[string]int{"a": 200}}
		c := newChecker(t, n)
		check(t, c, n, "a", nil, 1)
		time.Sleep(40 * time.Second)
		check(t, c, n, "a", nil, 1) // must not extend the approval
		n.status["a"] = 401         // the user logs out
		time.Sleep(19 * time.Second)
		check(t, c, n, "a", nil, 1)
		time.Sleep(time.Second)
		check(t, c, n, "a", ErrNotLoggedIn, 2)
		if c.approvals.Len() != 0 {
			t.Error("a refused user is still saved")
		}
		n.status["a"] = 200
		check(t, c, n, "a", nil, 3)
	})
}

func TestTimeCountsFromTheQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &authNode{status: map[string]int{"a": 200}, delay: 10 * time.Second}
		c := newChecker(t, n)
		check(t, c, n, "a", nil, 1)
		time.Sleep(50 * time.Second)
		check(t, c, n, "a", nil, 2)
	})
}

func TestOtherToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &authNode{status: map[string]int{"a": 200, "stranger": 403, "a-new": 200}}
		c := newChecker(t, n)
		check(t, c, n, "a", nil, 1)
		check(t, c, n, "stranger", ErrForbidden, 2)
		check(t, c, n, "stranger", ErrForbidden, 3) // a no is not remembered
		check(t, c, n, "a", nil, 3)                 // and did not remove the real user
		check(t, c, n, "a-new", nil, 4)             // logged in again
		check(t, c, n, "a-new", nil, 4)
	})
}

func TestAuthNodeFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &authNode{status: map[string]int{"a": 200, "broken": 500}}
		c := newChecker(t, n)
		check(t, c, n, "a", nil, 1)
		n.down = true
		check(t, c, n, "a", nil, 1) // still approved
		time.Sleep(time.Minute)
		for _, token := range []string{"a", "broken"} {
			err := c.Check(t.Context(), "s 1&x", token)
			if err == nil || errors.Is(err, ErrNotLoggedIn) || errors.Is(err, ErrForbidden) {
				t.Errorf("%s: got %v, want a failure that is not a refusal", token, err)
			}
			n.down = false
		}
	})
}

func TestBadInputIsRefusedWithoutAsking(t *testing.T) {
	n := &authNode{}
	c := newChecker(t, n)
	for _, tc := range []struct {
		id, token string
		want      error
	}{
		{"", "a", ErrBadID},
		{strings.Repeat("x", maxIDLen+1), "a", ErrBadID},
		{"s", "", ErrNotLoggedIn},
	} {
		if err := c.Check(t.Context(), tc.id, tc.token); err != tc.want || n.calls != 0 {
			t.Errorf("id %.5q token %q: got %v after %d calls, want %v", tc.id, tc.token, err, n.calls, tc.want)
		}
	}
	if _, err := New(nil, 1, time.Minute); err == nil {
		t.Error("no error without a node")
	}
	if _, err := New(c.node, 0.001, 0); err == nil {
		t.Error("no error without a ttl")
	}
	if _, err := New(c.node, 0, time.Minute); err == nil {
		t.Error("no error without cache space")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestConcurrentChecks(t *testing.T) {
	c := newChecker(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if cookie, err := r.Cookie(CookieName); err != nil || cookie.Value != "owner-"+r.URL.Query().Get("session_id") {
			rec.WriteHeader(http.StatusForbidden)
		}
		return rec.Result(), nil
	}))
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			id, other := string(rune('a'+i%5)), string(rune('a'+(i+1)%5))
			for range 100 {
				if err := c.Check(t.Context(), id, "owner-"+id); err != nil {
					t.Errorf("owner: %v", err)
				}
				if err := c.Check(t.Context(), id, "owner-"+other); err != ErrForbidden {
					t.Errorf("other user: got %v", err)
				}
			}
		})
	}
	wg.Wait()
}
