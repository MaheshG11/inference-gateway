package main

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"inference-gateway/internal/chatdb"
	upstream "inference-gateway/internal/worker"
)

// fakeChats holds one chat session, s1. If err is set, everything fails with it.
type fakeChats struct {
	err     error
	owner   string
	history []chatdb.Message
	added   chan chatdb.Message // gets the new messages, unless it is nil
	addErr  error
}

func (f *fakeChats) AddMessage(ctx context.Context, _ string, m chatdb.Message) (int, error) {
	if f.added != nil && f.addErr == nil && ctx.Err() == nil {
		f.added <- m
	}
	return 1, cmp.Or(f.addErr, ctx.Err())
}

func (f *fakeChats) Messages(_ context.Context, id string, limit int) ([]chatdb.Message, error) {
	if id != "s1" {
		return nil, f.err
	}
	return f.history[max(0, len(f.history)-limit):], f.err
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
		newHandler(&worker{chats: chats}).ServeHTTP(rec, req)
		got := rec.Body.String()
		if rec.Code != tc.want || !strings.Contains(got, tc.body) || strings.Contains(got, "secret") {
			t.Errorf("%s: got %d %s, want %d %s", name, rec.Code, got, tc.want, tc.body)
		}
		if tc.want == 201 && chats.owner != "bob" {
			t.Errorf("%s: session belongs to %q, want bob", name, chats.owner)
		}
	}
}

// newWorker returns a worker with room for 4 stored messages, whose router is h.
func newWorker(t *testing.T, chats chatStore, h http.HandlerFunc) *worker {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	router, err := upstream.New("router", srv.URL, 1, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	return &worker{chats: chats, router: router, maxHistory: 4}
}

func TestRoutes(t *testing.T) {
	wk := newWorker(t, &fakeChats{}, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("{}")) })
	const path = "/v1/chat/completions?session_id=s"
	for name, tc := range map[string]struct {
		path, user, body string
		want             int
	}{
		"text":          {path, "u", `{"model":"m","messages":[{"role":"user","content":"hi"}],"temperature":1}`, 200},
		"parts, stream": {path, "u", `{"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"stream":true}`, 200},
		"no session":    {"/v1/chat/completions", "u", `{"messages":[{"role":"user","content":"hi"}]}`, 400},
		"no messages":   {path, "u", `{"model":"m"}`, 400},
		"whole chat":    {path, "u", `{"messages":[{"role":"user","content":"a"},{"role":"assistant","content":"b"},{"role":"user","content":"c"}]}`, 400},
		"not the user":  {path, "u", `{"messages":[{"role":"assistant","content":"hi"}]}`, 400},
		"no content":    {path, "u", `{"messages":[{"role":"user","content":null}]}`, 400},
		"null":          {path, "u", `null`, 400},
		"not JSON":      {path, "u", `hello`, 400},
		"new session":   {"/v1/chat/sessions", "u", ``, 201},
		"no user":       {path, "", `{"messages":[{"role":"user","content":"hi"}]}`, 401},
		"new, no user":  {"/v1/chat/sessions", "", ``, 401},
		"other format":  {"/v1/messages?session_id=s", "u", `{}`, 404},
	} {
		req := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
		req.Header.Set("X-User-Id", tc.user)
		rec := httptest.NewRecorder()
		newHandler(wk).ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d %s, want %d", name, rec.Code, rec.Body, tc.want)
		}
	}
}

const question = `{"model":"m","temperature":1,"messages":[{"role":"user","content":"new"}]}`

// ask sends question to a real server around wk, as the gateway would.
func ask(t *testing.T, wk *worker) *http.Response {
	srv := httptest.NewServer(newHandler(wk))
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest("POST", srv.URL+"/v1/chat/completions?session_id=s1", strings.NewReader(question))
	req.Header.Set("X-User-Id", "ann")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestModelGetsHistory(t *testing.T) {
	chats := &fakeChats{history: []chatdb.Message{
		{Role: "user", Content: `"too old"`},
		{Role: "assistant", Content: `"its question is too old"`},
		{Role: "user", Content: `"never answered"`},
		{Role: "user", Content: `[{"type":"text","text":"q"}]`},
		{Role: "assistant", Content: `"a"`},
	}}
	var got, url, user string
	wk := newWorker(t, chats, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got, url, user = string(body), r.URL.String(), r.Header.Get("X-User-Id")
	})
	ask(t, wk)
	const want = `{"messages":[{"role":"user","content":[{"type":"text","text":"q"}]},` +
		`{"role":"assistant","content":"a"},{"role":"user","content":"new"}],"model":"m","temperature":1}`
	if got != want {
		t.Errorf("the model got %s, want %s", got, want)
	}
	if url != "/v1/chat/completions" || user != "" {
		t.Errorf("url %q, user %q", url, user)
	}
}

// The model sends the rest only after the client has the first part, so this hangs if
// the worker holds the answer back.
func TestStreamThenBreak(t *testing.T) {
	seen := make(chan struct{})
	wk := newWorker(t, &fakeChats{}, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: 1\n\n")
		w.(http.Flusher).Flush()
		<-seen
		io.WriteString(w, "data: 2\n\n")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	resp := ask(t, wk)
	first := make([]byte, 9)
	_, err := io.ReadFull(resp.Body, first)
	close(seen)
	if err != nil || string(first) != "data: 1\n\n" {
		t.Fatalf("first part: %q, %v", first, err)
	}
	if rest, err := io.ReadAll(resp.Body); err == nil {
		t.Errorf("a broken answer looks complete: %q", rest)
	}
}

func TestModelErrors(t *testing.T) {
	for status, want := range map[int]int{400: 400, 429: 429, 503: 503} {
		chats := &fakeChats{added: make(chan chatdb.Message, 9)}
		wk := newWorker(t, chats, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
		if got := ask(t, wk).StatusCode; got != want {
			t.Errorf("model answers %d: got %d, want %d", status, got, want)
		}
		if len(chats.added) != 0 {
			t.Errorf("model answers %d: something was stored", status)
		}
	}
	if got := ask(t, newWorker(t, &fakeChats{err: errors.New("down")}, nil)).StatusCode; got != 500 {
		t.Errorf("no history: got %d, want 500", got)
	}
}
