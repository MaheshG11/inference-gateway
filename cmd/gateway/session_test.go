package main

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

func TestWithSession(t *testing.T) {
	sessions := newSessions(t, fakeNode(t, func(w http.ResponseWriter, r *http.Request) {
		c, _ := r.Cookie(session.CookieName)
		switch id := r.URL.Query().Get("session_id"); {
		case id == "broken":
			w.WriteHeader(500)
		case c.Value != "alice":
			w.WriteHeader(401)
		case id != "hers":
			w.WriteHeader(403)
		}
	}))
	next := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }
	h := withSession(sessions, config.Anthropic, slog.New(slog.DiscardHandler), next)
	for name, tc := range map[string]struct {
		query, cookie string
		want          int
	}{
		"owner":             {"session_id=hers", "user_token=alice", 204},
		"other cookies too": {"a=b&session_id=hers", "x=y; user_token=alice", 204},
		"not her session":   {"session_id=his", "user_token=alice", 403},
		"bad token":         {"session_id=hers", "user_token=bob", 401},
		"no token":          {"session_id=hers", "x=y", 401},
		"no session":        {"", "user_token=alice", 400},
		"empty session":     {"session_id=", "user_token=alice", 400},
		"two sessions":      {"session_id=hers&session_id=his", "user_token=alice", 400},
		"hidden session":    {"session_id=hers&a;session_id=his", "user_token=alice", 400},
		"auth node fails":   {"session_id=broken", "user_token=alice", 502},
	} {
		req := httptest.NewRequest("POST", "/?"+tc.query, nil)
		req.Header.Set("Cookie", tc.cookie)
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
