package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRoutes(t *testing.T) {
	const user = `{"email":"a@b.c","password":"p"}`
	for name, tc := range map[string]struct {
		method, path, cookie, body string
		want                       int
	}{
		"signup":                {"POST", "/v1/auth/signup", "", user, 501},
		"signup, no password":   {"POST", "/v1/auth/signup", "", `{"email":"a@b.c"}`, 400},
		"login":                 {"POST", "/v1/auth/login", "", user, 501},
		"login, not JSON":       {"POST", "/v1/auth/login", "", `email=a`, 400},
		"login, huge body":      {"POST", "/v1/auth/login", "", strings.Repeat(" ", maxBody+1), 413},
		"logout":                {"POST", "/v1/auth/logout", "user_token=t", "", 501},
		"logout, no token":      {"POST", "/v1/auth/logout", "x=y", "", 401},
		"no chat sessions here": {"POST", "/v1/auth/sessions", "user_token=t", "", 404},
		"verify":                {"GET", "/v1/auth/verify?session_id=s", "user_token=t", "", 501},
		"verify, no token":      {"GET", "/v1/auth/verify?session_id=s", "", "", 401},
		"verify, no session ID": {"GET", "/v1/auth/verify", "user_token=t", "", 400},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Cookie", tc.cookie)
		rec := httptest.NewRecorder()
		newHandler().ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d %s, want %d", name, rec.Code, rec.Body, tc.want)
		}
	}
}
