package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRoutes(t *testing.T) {
	const path = "/v1/chat/completions?session_id=s"
	for name, tc := range map[string]struct {
		path, body string
		want       int
	}{
		"text":          {path, `{"model":"m","messages":[{"role":"user","content":"hi"}],"temperature":1}`, 501},
		"parts, stream": {path, `{"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"stream":true}`, 501},
		"no session":    {"/v1/chat/completions", `{"messages":[{"role":"user","content":"hi"}]}`, 400},
		"no messages":   {path, `{"model":"m"}`, 400},
		"not JSON":      {path, `hello`, 400},
		"new session":   {"/v1/chat/sessions", ``, 501},
		"other format":  {"/v1/messages?session_id=s", `{}`, 404},
	} {
		rec := httptest.NewRecorder()
		newHandler().ServeHTTP(rec, httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body)))
		if rec.Code != tc.want {
			t.Errorf("%s: got %d %s, want %d", name, rec.Code, rec.Body, tc.want)
		}
	}
}
