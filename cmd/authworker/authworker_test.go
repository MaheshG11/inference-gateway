package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"inference-gateway/internal/password"
	"inference-gateway/internal/userdb"
)

// fakeUsers has at most one user and keeps everything in memory.
type fakeUsers struct {
	err         error
	email, hash string
	blocked     bool
	logins      map[string]time.Duration // lifetime by token hash
	most        int                      // logins at the same time
}

func (f *fakeUsers) Create(_ context.Context, email, hash string) (userdb.User, error) {
	if f.err != nil {
		return userdb.User{}, f.err
	}
	f.email, f.hash = email, hash
	return userdb.User{ID: "u1"}, nil
}

func (f *fakeUsers) GetByEmail(_ context.Context, email string) (userdb.User, error) {
	if f.err != nil {
		return userdb.User{}, f.err
	}
	if email != f.email {
		return userdb.User{}, userdb.ErrNotFound
	}
	return userdb.User{ID: "u1", PasswordHash: f.hash}, nil
}

func (f *fakeUsers) AddLogin(_ context.Context, id string, hash []byte, lifetime time.Duration) error {
	if id != "u1" || f.blocked {
		return userdb.ErrNotFound
	}
	if f.logins == nil {
		f.logins = map[string]time.Duration{}
	}
	f.logins[string(hash)] = lifetime
	f.most = max(f.most, len(f.logins))
	return nil
}

func (f *fakeUsers) UserByToken(_ context.Context, hash []byte) (string, time.Duration, error) {
	if f.err != nil {
		return "", 0, f.err
	}
	left, ok := f.logins[string(hash)]
	if !ok {
		return "", 0, userdb.ErrNoLogin
	}
	return "u1", left, nil
}

func (f *fakeUsers) DeleteLogin(_ context.Context, hash []byte) error {
	delete(f.logins, string(hash))
	return f.err
}

func TestRoutes(t *testing.T) {
	const user = `{"email":"a@b.c","password":"long enough"}`
	for name, tc := range map[string]struct {
		method, path, cookie, body string
		want                       int
	}{
		"signup":                {"POST", "/v1/auth/signup", "", user, 201},
		"signup, no password":   {"POST", "/v1/auth/signup", "", `{"email":"a@b.c"}`, 400},
		"signup, short one":     {"POST", "/v1/auth/signup", "", `{"email":"a@b.c","password":"1234567"}`, 400},
		"signup, bad email":     {"POST", "/v1/auth/signup", "", `{"email":"a.b.c","password":"long enough"}`, 400},
		"login, no such user":   {"POST", "/v1/auth/login", "", user, 401},
		"login, not JSON":       {"POST", "/v1/auth/login", "", `email=a`, 400},
		"login, huge body":      {"POST", "/v1/auth/login", "", strings.Repeat(" ", maxBody+1), 413},
		"logout":                {"POST", "/v1/auth/logout", "user_token=t", "", 204},
		"logout, no token":      {"POST", "/v1/auth/logout", "x=y", "", 401},
		"no chat sessions here": {"POST", "/v1/auth/sessions", "user_token=t", "", 404},
		"verify, bad token":     {"GET", "/v1/auth/verify", "user_token=t", "", 401},
		"verify, no token":      {"GET", "/v1/auth/verify", "", "", 401},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Cookie", tc.cookie)
		rec := httptest.NewRecorder()
		newHandler(&fakeUsers{}).ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d %s, want %d", name, rec.Code, rec.Body, tc.want)
		}
	}
}

func signup(users userStore) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	body := strings.NewReader(`{"email":"a@b.c","password":"long enough"}`)
	newHandler(users).ServeHTTP(rec, httptest.NewRequest("POST", "/v1/auth/signup", body))
	return rec
}

func TestSignupStoresHashOnly(t *testing.T) {
	users := &fakeUsers{}
	rec := signup(users)
	if rec.Code != 201 || strings.TrimSpace(rec.Body.String()) != `{"user_id":"u1"}` {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
	if users.email != "a@b.c" || strings.Contains(users.hash, "long enough") {
		t.Errorf("stored %q with %q", users.email, users.hash)
	}
	if ok, err := password.Matches(t.Context(), "long enough", users.hash); !ok || err != nil {
		t.Errorf("the stored hash does not match the password: %v", err)
	}
}

func TestSignupFailures(t *testing.T) {
	if rec := signup(&fakeUsers{err: userdb.ErrEmailTaken}); rec.Code != 409 {
		t.Errorf("used email: got %d, want 409", rec.Code)
	}
	rec := signup(&fakeUsers{err: errors.New("secret detail")})
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "secret detail") {
		t.Errorf("database down: got %d %s, want 500 without the reason", rec.Code, rec.Body)
	}
}

func TestValidEmail(t *testing.T) {
	for email, want := range map[string]bool{
		"a@b.c": true, "first.last+tag@sub.example.com": true,
		"": false, "a": false, "@b.c": false, "a@": false, "a@b.c, d@e.f": false,
		"Ann <a@b.c>": false, " a@b.c": false, "a@b.c\n": false, "a\x00@b.c": false,
		strings.Repeat("a", 250) + "@b.c": true, strings.Repeat("a", 251) + "@b.c": false,
	} {
		if got := validEmail(email); got != want {
			t.Errorf("%q: got %v, want %v", email, got, want)
		}
	}
}

func call(users userStore, method, path, cookie, body string) *http.Response {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Cookie", cookie)
	rec := httptest.NewRecorder()
	newHandler(users).ServeHTTP(rec, req)
	return rec.Result()
}

const login, verify, logout = "/v1/auth/login", "/v1/auth/verify", "/v1/auth/logout"

// logIn returns the cookie of a new login, as a browser would send it.
func logIn(t *testing.T, users userStore, oldCookie string) string {
	t.Helper()
	resp := call(users, "POST", login, oldCookie, `{"email":"a@b.c","password":"long enough"}`)
	if resp.StatusCode != 200 || len(resp.Cookies()) != 1 {
		t.Fatalf("got %d with cookies %v", resp.StatusCode, resp.Cookies())
	}
	c := resp.Cookies()[0]
	if c.Name != "user_token" || len(c.Value) != 26 || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge != 7*24*3600 {
		t.Errorf("unexpected cookie: %+v", c)
	}
	return "user_token=" + c.Value
}

func TestLoginVerifyLogout(t *testing.T) {
	users := &fakeUsers{}
	signup(users)
	phone, laptop := logIn(t, users, ""), logIn(t, users, "")
	if phone == laptop {
		t.Fatal("two logins got the same token")
	}
	for hash := range users.logins {
		if strings.Contains(phone+laptop, hash) {
			t.Error("the token itself was stored")
		}
	}
	resp := call(users, "GET", verify, phone, "")
	if body, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || strings.TrimSpace(string(body)) != `{"user_id":"u1","expires_in":604800}` {
		t.Errorf("verify: got %d %s", resp.StatusCode, body)
	}

	resp = call(users, "POST", logout, phone, "")
	if c := resp.Cookies(); resp.StatusCode != 204 || len(c) != 1 || c[0].MaxAge >= 0 || c[0].Value != "" {
		t.Errorf("logout: got %d with cookies %v", resp.StatusCode, c)
	}
	if got := call(users, "GET", verify, phone, "").StatusCode; got != 401 {
		t.Errorf("after logout: got %d, want 401", got)
	}
	if got := call(users, "GET", verify, laptop, "").StatusCode; got != 200 {
		t.Errorf("other device after logout: got %d, want 200", got)
	}
}

func TestLoginAgainReplacesThisDevice(t *testing.T) {
	users := &fakeUsers{}
	signup(users)
	first := logIn(t, users, "")
	second := logIn(t, users, first)
	if a, b := call(users, "GET", verify, first, "").StatusCode, call(users, "GET", verify, second, "").StatusCode; a != 401 || b != 200 {
		t.Errorf("old login: %d, new login: %d; want 401 and 200", a, b)
	}
	if users.most != 1 {
		t.Error("the new login was added before the old one ended")
	}
	// Someone who fails to log in must not end the login that is there.
	call(users, "POST", login, second, `{"email":"a@b.c","password":"wrong one"}`)
	if got := call(users, "GET", verify, second, "").StatusCode; got != 200 {
		t.Errorf("after a failed login: got %d, want 200", got)
	}
}

// The three kinds of refusal must look the same, and take a similar time.
func TestRefusedLogin(t *testing.T) {
	var bodies []string
	took := map[string]time.Duration{}
	for name, tc := range map[string]struct {
		blocked bool
		body    string
	}{
		"wrong password": {false, `{"email":"a@b.c","password":"wrong one"}`},
		"unknown email":  {false, `{"email":"x@b.c","password":"long enough"}`},
		"blocked":        {true, `{"email":"a@b.c","password":"long enough"}`},
	} {
		users := &fakeUsers{}
		signup(users)
		users.blocked = tc.blocked
		start := time.Now()
		resp := call(users, "POST", login, "", tc.body)
		took[name] = time.Since(start)
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 401 || len(resp.Cookies()) != 0 || len(users.logins) != 0 {
			t.Errorf("%s: got %d with cookies %v", name, resp.StatusCode, resp.Cookies())
		}
		bodies = append(bodies, string(body))
	}
	if took["unknown email"] < took["wrong password"]/4 {
		t.Errorf("an unknown email is refused faster: %v", took)
	}
	if bodies[0] != bodies[1] || bodies[1] != bodies[2] {
		t.Errorf("the answers differ: %q", bodies)
	}
}

func TestDatabaseDown(t *testing.T) {
	users := &fakeUsers{err: errors.New("down")}
	for path, method := range map[string]string{login: "POST", logout: "POST", verify: "GET"} {
		resp := call(users, method, path, "user_token=t", `{"email":"a@b.c","password":"long enough"}`)
		if resp.StatusCode != 500 || len(resp.Cookies()) != 0 {
			t.Errorf("%s: got %d with cookies %v, want 500 without any", path, resp.StatusCode, resp.Cookies())
		}
	}
}
