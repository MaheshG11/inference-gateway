package session

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"inference-gateway/internal/cache"
)

// Reasons to refuse a chat session. Any other error from Chats.Check means that no
// chat node could be asked.
var (
	ErrBadID     = errors.New("session_id is missing or not valid")
	ErrNoSession = errors.New("chat session does not exist")
	ErrForbidden = errors.New("chat session belongs to another user")
)

const maxChatID = 128

// Asker sends a question to any chat node. The chat balancer is one.
type Asker interface {
	Ask(r *http.Request) (status int, answer []byte, err error)
}

// Chats knows which user each chat session belongs to. It is safe for concurrent
// use.
type Chats struct {
	nodes  Asker
	owners *cache.Cache[string, string] // user ID by chat session ID
}

// NewChats returns a Chats that asks nodes about sessions it does not know. An
// owner never changes, so entries do not expire; cacheGB limits the memory, and
// the session used longest ago makes room for a new one.
func NewChats(nodes Asker, cacheGB float64) (*Chats, error) {
	if nodes == nil {
		return nil, errors.New("session: chat nodes are required")
	}
	owners, err := cache.New[string, string](cacheGB, entrySize)
	if err != nil {
		return nil, fmt.Errorf("session: chats: %w", err)
	}
	return &Chats{nodes: nodes, owners: owners}, nil
}

// Check returns nil if chat session id belongs to the user.
func (c *Chats) Check(ctx context.Context, id, userID string) error {
	if !validChatID(id) {
		return ErrBadID
	}
	owner, ok := c.owners.Get(id)
	if !ok {
		var err error
		if owner, err = c.ask(ctx, id); err != nil {
			return err // not remembered: the session may be created later
		}
		// id can be part of a long URL; the clone lets the rest be freed.
		c.owners.Put(strings.Clone(id), owner)
	}
	if owner != userID {
		return ErrForbidden
	}
	return nil
}

// ask returns the owner of a chat session.
func (c *Chats) ask(ctx context.Context, id string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/v1/chat/sessions/"+id, nil)
	if err != nil {
		return "", err
	}
	status, answer, err := c.nodes.Ask(req)
	if err != nil {
		return "", err
	}
	switch status {
	case http.StatusOK:
		a, err := readAnswer(answer)
		return a.UserID, err
	case http.StatusNotFound:
		return "", ErrNoSession
	}
	return "", fmt.Errorf("chat node answered %d to a session check", status)
}

// validChatID allows only letters, digits, - and _. The ID becomes part of a path,
// where something like ../ would lead to another route of the node.
func validChatID(id string) bool {
	if id == "" || len(id) > maxChatID {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
