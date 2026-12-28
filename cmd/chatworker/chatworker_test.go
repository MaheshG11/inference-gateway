package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"inference-gateway/internal/chatdb"
)

// fakeChats holds one chat session, s1. If err is set, everything fails with it.
type fakeChats struct {
	err   error
	owner string
}

func (f *fakeChats) CreateSession(_ context.Context, userID string) (string, error) {
	f.owner = userID
	return "s1", f.err
}

func (f *fakeChats) Owner(_ context.Context, id string) (string, error) {
	if f.err == nil && id != "s1" {
		return "", chatdb.ErrNotFound
	}
	return f.owner, f.err
}

func TestSessions(t *testing.T) {
	broken := errors.New("secret detail")
	for name, tc := range map[string]struct {
		method, path string
		err          error
		want         int
		body         string
	}{
		"create":         {"POST", "/v1/chat/sessions", nil, 201, `{"session_id":"s1"}`},
		"create, broken": {"POST", "/v1/chat/sessions", broken, 500, "creating a chat session failed"},
		"owner":          {"GET", "/v1/chat/sessions/s1", nil, 200, `{"user_id":"ann"}`},
		"no session":     {"GET", "/v1/chat/sessions/s2", nil, 404, "not found"},
		"owner, broken":  {"GET", "/v1/chat/sessions/s1", broken, 500, "looking up a chat session failed"},
	} {
		chats := &fakeChats{err: tc.err, owner: "ann"}
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("X-User-Id", "bob")
		rec := httptest.NewRecorder()
		newHandler(chats).ServeHTTP(rec, req)
		got := rec.Body.String()
		if rec.Code != tc.want || !strings.Contains(got, tc.body) || strings.Contains(got, "secret") {
			t.Errorf("%s: got %d %s, want %d %s", name, rec.Code, got, tc.want, tc.body)
		}
		if tc.want == 201 && chats.owner != "bob" {
			t.Errorf("%s: session belongs to %q, want bob", name, chats.owner)
		}
	}
}

func TestRoutes(t *testing.T) {
	const path = "/v1/chat/completions?session_id=s"
	for name, tc := range map[string]struct {
		path, user, body string
		want             int
	}{
		"text":          {path, "u", `{"model":"m","messages":[{"role":"user","content":"hi"}],"temperature":1}`, 501},
		"parts, stream": {path, "u", `{"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"stream":true}`, 501},
		"no session":    {"/v1/chat/completions", "u", `{"messages":[{"role":"user","content":"hi"}]}`, 400},
		"no messages":   {path, "u", `{"model":"m"}`, 400},
		"not JSON":      {path, "u", `hello`, 400},
		"new session":   {"/v1/chat/sessions", "u", ``, 201},
		"no user":       {path, "", `{"messages":[{"role":"user","content":"hi"}]}`, 401},
		"new, no user":  {"/v1/chat/sessions", "", ``, 401},
		"other format":  {"/v1/messages?session_id=s", "u", `{}`, 404},
	} {
		req := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
		req.Header.Set("X-User-Id", tc.user)
		rec := httptest.NewRecorder()
		newHandler(&fakeChats{}).ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d %s, want %d", name, rec.Code, rec.Body, tc.want)
		}
	}
}
