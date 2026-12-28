package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"inference-gateway/internal/balancer"
	"inference-gateway/internal/config"
	"inference-gateway/internal/session"
)

// newSessions returns a checker that asks the auth node at url.
func newSessions(t *testing.T, url string) *session.Checker {
	t.Helper()
	node, err := newAuthNode(url, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c, err := session.New(node, 0.001, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type askFunc func(*http.Request) (int, []byte, error)

func (f askFunc) Ask(r *http.Request) (int, []byte, error) { return f(r) }

func everyChatIsAlices(*http.Request) (int, []byte, error) {
	return 200, []byte(`{"user_id":"alice"}`), nil
}

func newChats(t *testing.T, nodes session.Asker) *session.Chats {
	t.Helper()
	c, err := session.NewChats(nodes, 0.001)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestWithChat(t *testing.T) {
	chats := newChats(t, askFunc(func(r *http.Request) (int, []byte, error) {
		switch r.URL.Path {
		case "/v1/chat/sessions/hers":
			return 200, []byte(`{"user_id":"alice"}`), nil
		case "/v1/chat/sessions/his":
			return 200, []byte(`{"user_id":"bob"}`), nil
		case "/v1/chat/sessions/busy":
			return 0, nil, balancer.ErrFull
		case "/v1/chat/sessions/broken":
			return 500, nil, nil
		}
		return 404, nil, nil
	}))
	h := withChat(chats, config.Anthropic, slog.New(slog.DiscardHandler), func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	for query, want := range map[string]int{
		"session_id=hers":                  204,
		"a=b&session_id=hers":              204,
		"session_id=his":                   403,
		"session_id=none":                  404,
		"":                                 400,
		"session_id=":                      400,
		"session_id=../x":                  400,
		"session_id=hers&session_id=his":   400,
		"session_id=hers&a;session_id=his": 400,
		"session_id=busy":                  503,
		"session_id=broken":                502,
	} {
		req := httptest.NewRequest("POST", "/?"+query, nil)
		req.Header.Set(session.UserHeader, "alice")
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != want {
			t.Errorf("%q: got %d, want %d", query, rec.Code, want)
		}
		if rec.Code != 204 && !strings.Contains(rec.Body.String(), `"type":"error"`) {
			t.Errorf("%q: not an Anthropic error: %s", query, rec.Body)
		}
	}
}

func TestWithLogin(t *testing.T) {
	sessions := newSessions(t, fakeNode(t, func(w http.ResponseWriter, r *http.Request) {
		switch c, _ := r.Cookie(session.CookieName); c.Value {
		case "t1":
			io.WriteString(w, `{"user_id":"alice"}`)
		case "broken":
			w.WriteHeader(500)
		default:
			w.WriteHeader(401)
		}
	}))
	next := func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Values(session.UserHeader); len(got) != 1 || got[0] != "alice" {
			t.Errorf("next got user %q, want only alice", got)
		}
		w.WriteHeader(204)
	}
	h := withLogin(sessions, config.Anthropic, slog.New(slog.DiscardHandler), next)
	for name, tc := range map[string]struct {
		cookie string
		want   int
	}{
		"logged in":         {"user_token=t1", 204},
		"other cookies too": {"x=y; user_token=t1", 204},
		"bad token":         {"user_token=t2", 401},
		"no token":          {"x=y", 401},
		"auth node fails":   {"user_token=broken", 502},
	} {
		req := httptest.NewRequest("POST", "/", nil)
		req.Header.Set("Cookie", tc.cookie)
		// A client must not be able to choose who it is.
		req.Header.Add(session.UserHeader, "bob")
		req.Header.Add(session.UserHeader, "carol")
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d, want %d", name, rec.Code, tc.want)
		}
		if rec.Code != 204 && !strings.Contains(rec.Body.String(), `"type":"error"`) {
			t.Errorf("%s: not an Anthropic error: %s", name, rec.Body)
		}
	}
}

func TestLogoutIsNoticedAtOnce(t *testing.T) {
	for name, logoutStatus := range map[string]int{"logout works": 200, "its answer is an error": 500} {
		var mu sync.Mutex
		users := map[string]string{"phone": "alice", "laptop": "alice"}
		var duringLogout func()
		url := fakeNode(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/auth/logout" {
				duringLogout()
			}
			mu.Lock()
			defer mu.Unlock()
			c, _ := r.Cookie(session.CookieName)
			if r.URL.Path == "/v1/auth/logout" {
				delete(users, c.Value)
				w.WriteHeader(logoutStatus)
			} else if id := users[c.Value]; id != "" {
				io.WriteString(w, `{"user_id":"`+id+`","expires_in":3600}`)
			} else {
				w.WriteHeader(401)
			}
		})
		node, err := newAuthNode(url, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		log, sessions, mux := slog.New(slog.DiscardHandler), newSessions(t, url), http.NewServeMux()
		addAuthRoutes(mux, node, sessions, log)
		mux.Handle("POST /chat", withLogin(sessions, config.OpenAI, log, func(http.ResponseWriter, *http.Request) {}))
		call := func(path, token string, want int) {
			t.Helper()
			req := httptest.NewRequest("POST", path, nil)
			req.Header.Set("Cookie", "user_token="+token)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Errorf("%s: %s as %s: got %d, want %d", name, path, token, rec.Code, want)
			}
		}
		// A chat request just before the login ends must not keep it in the cache.
		duringLogout = func() { call("/chat", "phone", 200) }
		call("/chat", "phone", 200)
		call("/chat", "laptop", 200)
		call("/v1/auth/logout", "phone", logoutStatus)
		call("/chat", "phone", 401)
		call("/chat", "laptop", 200) // the other device stays logged in
	}
}
