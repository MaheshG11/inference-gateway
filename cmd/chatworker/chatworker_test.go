package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSessionOwner(t *testing.T) {
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, httptest.NewRequest("GET", "/v1/chat/sessions/s", nil))
	if rec.Code != 501 {
		t.Errorf("got %d, want 501", rec.Code)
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
		"new session":   {"/v1/chat/sessions", "u", ``, 501},
		"no user":       {path, "", `{"messages":[{"role":"user","content":"hi"}]}`, 401},
		"new, no user":  {"/v1/chat/sessions", "", ``, 401},
		"other format":  {"/v1/messages?session_id=s", "u", `{}`, 404},
	} {
		req := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
		req.Header.Set("X-User-Id", tc.user)
		rec := httptest.NewRecorder()
		newHandler().ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d %s, want %d", name, rec.Code, rec.Body, tc.want)
		}
	}
}
