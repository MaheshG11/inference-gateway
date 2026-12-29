package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"inference-gateway/internal/chatdb"
)

// part is one event of a streamed answer.
func part(text string) string {
	return fmt.Sprintf(`data: {"model":"m1","choices":[{"index":0,"delta":{"content":%q},"finish_reason":null}]}`+"\n\n", text)
}

const (
	role = `data: {"model":"m1","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}` + "\n\n"
	stop = `data: {"model":"m1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	done = "data: [DONE]\n\n"
)

// send streams each of parts on its own.
func send(w http.ResponseWriter, parts ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, p := range parts {
		io.WriteString(w, p)
		w.(http.Flusher).Flush()
	}
}

func checkStored(t *testing.T, chats *fakeChats, answer string, status chatdb.Status) {
	t.Helper()
	if q, want := <-chats.added, (chatdb.Message{Role: "user", Content: `"new"`, Status: chatdb.Complete}); q != want {
		t.Errorf("question: got %+v, want %+v", q, want)
	}
	if a, want := <-chats.added, (chatdb.Message{Role: "assistant", Content: answer, Model: "m1", Status: status}); a != want {
		t.Errorf("answer: got %+v, want %+v", a, want)
	}
}

// The model waits before [DONE], so this also shows that the answer is stored by the
// time the client sees its last part.
func TestStoresStream(t *testing.T) {
	seen := make(chan struct{})
	chats := &fakeChats{added: make(chan chatdb.Message, 9)}
	hello := part("Hel")
	other := `data: {"choices":[{"index":1,"delta":{"content":"no"},"finish_reason":"stop"}]}` + "\n\n"
	wk := newWorker(t, chats, func(w http.ResponseWriter, _ *http.Request) {
		send(w, role, hello[:20], hello[20:], other, part("lo \"you\"\n"), stop)
		<-seen
		send(w, done)
	})
	resp := ask(t, wk)
	want := role + hello + other + part("lo \"you\"\n") + stop
	got := make([]byte, len(want))
	_, err := io.ReadFull(resp.Body, got)
	stored := len(chats.added)
	close(seen)
	if err != nil || string(got) != want || stored != 2 {
		t.Fatalf("got %q, %v, want %q; %d messages stored, want 2", got, err, want, stored)
	}
	checkStored(t, chats, `"Hello \"you\"\n"`, chatdb.Complete)
	if rest, err := io.ReadAll(resp.Body); err != nil || string(rest) != done {
		t.Errorf("end: got %q, %v", rest, err)
	}
	if len(chats.added) != 0 {
		t.Error("the answer was stored twice")
	}
}

func TestStoresCutOff(t *testing.T) {
	for name, end := range map[string]func(w http.ResponseWriter, r *http.Request){
		"model breaks off": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"model reports an error": func(w http.ResponseWriter, _ *http.Request) {
			send(w, `data: {"error":{"message":"out of memory"}}`+"\n\n", done)
		},
		"user leaves": func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, // hangs if not stopped
	} {
		t.Run(name, func(t *testing.T) {
			chats := &fakeChats{added: make(chan chatdb.Message, 9)}
			resp := ask(t, newWorker(t, chats, func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body) // or the server does not notice that the caller left
				send(w, part("Hel"))
				end(w, r)
			}))
			io.ReadFull(resp.Body, make([]byte, len(part("Hel"))))
			if name == "user leaves" {
				resp.Body.Close()
			}
			checkStored(t, chats, `"Hel"`, chatdb.CutOff)
		})
	}
}

func TestStoresWholeAnswer(t *testing.T) {
	const body = `{"model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}]}`
	chats := &fakeChats{added: make(chan chatdb.Message, 9)}
	breaks := false
	wk := newWorker(t, chats, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		if breaks {
			io.WriteString(w, body[:20])
			panic(http.ErrAbortHandler)
		}
		io.WriteString(w, body)
	})
	if got, err := io.ReadAll(ask(t, wk).Body); err != nil || string(got) != body {
		t.Errorf("got %q, %v", got, err)
	}
	checkStored(t, chats, `"Hello"`, chatdb.Complete)

	// The gateway tries this again, so nothing may be stored yet.
	breaks = true
	if resp := ask(t, wk); resp.StatusCode != 500 || len(chats.added) != 0 {
		t.Errorf("broken: got %d and %d stored messages, want 500 and 0", resp.StatusCode, len(chats.added))
	}
}

func TestCannotStoreQuestion(t *testing.T) {
	asked := false
	wk := newWorker(t, &fakeChats{addErr: errors.New("down")}, func(w http.ResponseWriter, _ *http.Request) {
		asked = true
		send(w, part("Hel"), stop, done)
	})
	if got := ask(t, wk).StatusCode; got != 500 {
		t.Errorf("not stored: got %d, want 500", got)
	}

	asked = false
	req := httptest.NewRequest("POST", "/v1/chat/completions?session_id=s1",
		strings.NewReader(`{"messages":[{"role":"user","content":"`+strings.Repeat("a", chatdb.MaxContent)+`"}]}`))
	req.Header.Set("X-User-Id", "ann")
	rec := httptest.NewRecorder()
	newHandler(wk).ServeHTTP(rec, req)
	if rec.Code != 413 || asked {
		t.Errorf("too large: got %d, want 413; model asked: %v", rec.Code, asked)
	}
}
