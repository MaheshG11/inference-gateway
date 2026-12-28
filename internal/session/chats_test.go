package session

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// chatNodes answers in memory and counts the questions.
type chatNodes struct {
	owners map[string]string // by session ID; 404 if missing
	status int               // answers this instead, if set
	err    error
	calls  int
}

func (n *chatNodes) Ask(r *http.Request) (int, []byte, error) {
	n.calls++
	id, ok := strings.CutPrefix(r.URL.Path, "/v1/chat/sessions/")
	switch owner := n.owners[id]; {
	case n.err != nil:
		return 0, nil, n.err
	case n.status != 0:
		return n.status, nil, nil
	case r.Method != "GET" || !ok:
		return 400, nil, nil
	case owner == "":
		return 404, nil, nil
	default:
		return 200, []byte(`{"user_id":"` + owner + `"}`), nil
	}
}

func newChats(t *testing.T, n Asker) *Chats {
	t.Helper()
	c, err := NewChats(n, 0.001)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func checkChat(t *testing.T, c *Chats, n *chatNodes, id, user string, want error, calls int) {
	t.Helper()
	if err := c.Check(t.Context(), id, user); !errors.Is(err, want) || n.calls != calls {
		t.Errorf("%s as %s: got %v after %d calls, want %v after %d", id, user, err, n.calls, want, calls)
	}
}

func TestOwnerIsRememberedForever(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &chatNodes{owners: map[string]string{"hers": "alice", "his": "bob"}}
		c := newChats(t, n)
		checkChat(t, c, n, "hers", "bob", ErrForbidden, 1) // a stranger asks first
		checkChat(t, c, n, "hers", "alice", nil, 1)
		checkChat(t, c, n, "his", "alice", ErrForbidden, 2)
		n.err = errors.New("all nodes are down")
		time.Sleep(365 * 24 * time.Hour)
		checkChat(t, c, n, "hers", "alice", nil, 2)
		checkChat(t, c, n, "hers", "bob", ErrForbidden, 2)
	})
}

func TestUnknownSessionIsNotRemembered(t *testing.T) {
	n := &chatNodes{owners: map[string]string{}}
	c := newChats(t, n)
	checkChat(t, c, n, "new", "alice", ErrNoSession, 1)
	n.owners["new"] = "alice"
	checkChat(t, c, n, "new", "alice", nil, 2)
}

func TestChatNodeFailure(t *testing.T) {
	for name, n := range map[string]*chatNodes{
		"no answer": {err: errors.New("down")},
		"error":     {status: 501},
		"no owner":  {status: 200},
	} {
		c := newChats(t, n)
		err := c.Check(t.Context(), "s", "alice")
		if err == nil || errors.Is(err, ErrNoSession) || errors.Is(err, ErrForbidden) || c.owners.Len() != 0 {
			t.Errorf("%s: got %v with %d saved, want a failure that is not a refusal", name, err, c.owners.Len())
		}
	}
}

func TestBadChatIDIsRefusedWithoutAsking(t *testing.T) {
	n := &chatNodes{}
	c := newChats(t, n)
	for _, id := range []string{"", "..", "a/b", "a%2Fb", "a?b", "a b", "é", strings.Repeat("x", maxChatID+1)} {
		checkChat(t, c, n, id, "alice", ErrBadID, 0)
	}
	checkChat(t, c, n, "azAZ09-_", "alice", ErrNoSession, 1)
	if _, err := NewChats(nil, 1); err == nil {
		t.Error("no error without nodes")
	}
	if _, err := NewChats(n, 0); err == nil {
		t.Error("no error without cache space")
	}
}
