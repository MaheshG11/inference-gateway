package session

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"inference-gateway/internal/worker"
)

// authNode answers login checks in memory. Without a network, synctest can run the
// tests on a fake clock.
type authNode struct {
	users map[string]string // user ID by token; 401 if missing
	left  int               // seconds that logins still last; a week if 0
	delay time.Duration
	down  bool
	calls int
}

func (n *authNode) RoundTrip(r *http.Request) (*http.Response, error) {
	n.calls++
	time.Sleep(n.delay)
	if n.down {
		return nil, errors.New("connection refused")
	}
	return answer(r, n.users, cmp.Or(n.left, 7*24*3600)), nil
}

func answer(r *http.Request, users map[string]string, left int) *http.Response {
	rec := httptest.NewRecorder()
	cookie, err := r.Cookie(CookieName)
	if err != nil || r.Method != "GET" || r.URL.String() != "http://auth.invalid/v1/auth/verify" {
		rec.WriteHeader(http.StatusBadRequest)
	} else if id, ok := users[cookie.Value]; ok {
		fmt.Fprintf(rec, `{"user_id":%q,"expires_in":%d}`, id, left)
	} else {
		rec.WriteHeader(http.StatusUnauthorized)
	}
	return rec.Result()
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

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

// check expects user, or a refusal if user is empty. It also verifies how many
// times the auth node has been asked in total.
func check(t *testing.T, c *Checker, n *authNode, token, user string, calls int) {
	t.Helper()
	var want error
	if user == "" {
		want = ErrNotLoggedIn
	}
	if got, err := c.Check(t.Context(), token); got != user || !errors.Is(err, want) || n.calls != calls {
		t.Errorf("got %q, %v after %d calls; want %q, %v after %d", got, err, n.calls, user, want, calls)
	}
}

func TestLoginIsRememberedUntilItExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &authNode{users: map[string]string{"a": "alice"}}
		c := newChecker(t, n)
		check(t, c, n, "a", "alice", 1)
		time.Sleep(40 * time.Second)
		check(t, c, n, "a", "alice", 1) // must not extend the login
		delete(n.users, "a")            // she logs out
		time.Sleep(19 * time.Second)
		check(t, c, n, "a", "alice", 1)
		time.Sleep(time.Second)
		check(t, c, n, "a", "", 2)
		if c.logins.Len() != 0 {
			t.Error("a refused login is still saved")
		}
		check(t, c, n, "a", "", 3) // a no is not remembered
	})
}

func TestTimeCountsFromTheQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &authNode{users: map[string]string{"a": "alice"}, delay: 10 * time.Second}
		c := newChecker(t, n)
		check(t, c, n, "a", "alice", 1)
		time.Sleep(50 * time.Second)
		check(t, c, n, "a", "alice", 2)
	})
}

func TestLoginThatExpiresSoonerIsNotUsedLonger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &authNode{users: map[string]string{"a": "alice"}, left: 20, delay: time.Second}
		c := newChecker(t, n)
		check(t, c, n, "a", "alice", 1) // counts from the question: 19 seconds remain
		time.Sleep(18 * time.Second)
		check(t, c, n, "a", "alice", 1)
		delete(n.users, "a")
		time.Sleep(time.Second)
		check(t, c, n, "a", "", 2)
	})
}

// Whatever the number is, the login is not used for longer than the ttl.
func TestOddExpiry(t *testing.T) {
	for left, remembered := range map[int]bool{-1: false, math.MinInt64: false, 61: true, math.MaxInt64: true} {
		synctest.Test(t, func(t *testing.T) {
			n := &authNode{users: map[string]string{"a": "alice"}, left: left}
			c := newChecker(t, n)
			calls := 1
			check(t, c, n, "a", "alice", calls)
			if !remembered {
				calls++
			}
			time.Sleep(59 * time.Second)
			check(t, c, n, "a", "alice", calls)
			time.Sleep(time.Minute)
			check(t, c, n, "a", "alice", calls+1)
		})
	}
}

func TestEachTokenHasItsOwnUser(t *testing.T) {
	n := &authNode{users: map[string]string{"phone": "alice", "laptop": "alice", "b": "bob"}}
	c := newChecker(t, n)
	check(t, c, n, "phone", "alice", 1)
	check(t, c, n, "laptop", "alice", 2)
	check(t, c, n, "b", "bob", 3)
	check(t, c, n, "stranger", "", 4)
	check(t, c, n, "", "", 4) // refused without asking
	check(t, c, n, "phone", "alice", 4)
	check(t, c, n, "b", "bob", 4)
}

func TestAuthNodeFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &authNode{users: map[string]string{"a": "alice"}}
		c := newChecker(t, n)
		check(t, c, n, "a", "alice", 1)
		n.down = true
		check(t, c, n, "a", "alice", 1) // still remembered
		time.Sleep(time.Minute)
		if id, err := c.Check(t.Context(), "a"); id != "" || err == nil || errors.Is(err, ErrNotLoggedIn) {
			t.Errorf("got %q, %v; want a failure that is not a refusal", id, err)
		}
	})
}

// None of these may let someone in, or count as "not logged in".
func TestUnusableAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"error":     {500, `{"user_id":"alice"}`},
		"not built": {501, ``},
		"empty":     {200, ``},
		"no user":   {200, `{}`},
		"not JSON":  {200, `alice`},
		"long ID":   {200, `{"user_id":"` + strings.Repeat("x", maxUserID+1) + `"}`},
	} {
		c := newChecker(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.WriteHeader(tc.status)
			io.WriteString(rec, tc.body)
			return rec.Result(), nil
		}))
		if id, err := c.Check(t.Context(), "a"); id != "" || err == nil || errors.Is(err, ErrNotLoggedIn) || c.logins.Len() != 0 {
			t.Errorf("%s: got %q, %v with %d saved", name, id, err, c.logins.Len())
		}
	}
}

func TestNewRejectsBadInput(t *testing.T) {
	node := newChecker(t, &authNode{}).node
	if _, err := New(nil, 1, time.Minute); err == nil {
		t.Error("no error without a node")
	}
	if _, err := New(node, 0.001, 0); err == nil {
		t.Error("no error without a ttl")
	}
	if _, err := New(node, 0, time.Minute); err == nil {
		t.Error("no error without cache space")
	}
}

func TestConcurrentChecks(t *testing.T) {
	users := map[string]string{"a": "alice", "b": "bob", "c": "carol"}
	c := newChecker(t, roundTripFunc(func(r *http.Request) (*http.Response, error) { return answer(r, users, 3600), nil }))
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for range 100 {
				for token, user := range users {
					if id, err := c.Check(t.Context(), token); id != user || err != nil {
						t.Errorf("token %s: got %q, %v", token, id, err)
					}
				}
				if _, err := c.Check(t.Context(), "stranger"); err != ErrNotLoggedIn {
					t.Errorf("stranger: got %v", err)
				}
			}
		})
	}
	wg.Wait()
}
