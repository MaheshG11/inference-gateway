// Package session decides whether a user may use a chat session. The auth node
// makes the decision; it is remembered for a short time.
package session

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"inference-gateway/internal/cache"
	"inference-gateway/internal/worker"
)

// CookieName is the cookie that holds the user's token. The auth node sets it.
const CookieName = "user_token"

// Reasons to refuse a request. Any other error from Check means that the auth
// node could not be asked.
var (
	ErrBadID       = errors.New("session ID is missing or too long")
	ErrNotLoggedIn = errors.New("user is not logged in")
	ErrForbidden   = errors.New("user may not use this session")
)

const (
	maxIDLen = 128
	// entrySize is the most a cached session takes: its ID and an approval.
	entrySize = 256
)

// approval is a yes from the auth node.
type approval struct {
	token [sha256.Size]byte // a hash, so that memory holds no usable tokens
	asked time.Time
}

func (a approval) matches(token [sha256.Size]byte) bool {
	return subtle.ConstantTimeCompare(a.token[:], token[:]) == 1
}

// Checker is safe for concurrent use.
type Checker struct {
	node      *worker.Worker
	ttl       time.Duration
	approvals *cache.Cache[string, approval] // by session ID
}

// New returns a Checker that asks node, which must forward the Cookie header.
// An approval is used for ttl before node is asked again, so that is also how
// long a user can go on after logging out. cacheGB limits the memory used.
func New(node *worker.Worker, cacheGB float64, ttl time.Duration) (*Checker, error) {
	if node == nil {
		return nil, errors.New("session: auth node is required")
	}
	if ttl <= 0 {
		return nil, errors.New("session: ttl must be positive")
	}
	approvals, err := cache.New[string, approval](cacheGB, entrySize)
	if err != nil {
		return nil, fmt.Errorf("session: %w", err)
	}
	return &Checker{node: node, ttl: ttl, approvals: approvals}, nil
}

// Check returns nil if the user with this token may use session id.
func (c *Checker) Check(ctx context.Context, id, token string) error {
	if id == "" || len(id) > maxIDLen {
		return ErrBadID
	}
	if token == "" {
		return ErrNotLoggedIn
	}
	hash := sha256.Sum256([]byte(token))
	saved, ok := c.approvals.Get(id)
	known := ok && saved.matches(hash)
	if known && time.Since(saved.asked) < c.ttl {
		return nil // saved.asked stays the same: only the auth node can extend it
	}

	// Taken before asking, so a slow answer does not make the approval last longer.
	asked := time.Now()
	err := c.ask(ctx, id, token)
	switch {
	case err == nil:
		// id can be part of a long URL; the clone lets the rest be freed.
		c.approvals.Put(strings.Clone(id), approval{token: hash, asked: asked})
	case known && (errors.Is(err, ErrNotLoggedIn) || errors.Is(err, ErrForbidden)):
		// Only for the saved token: a wrong one must not remove the real user.
		c.approvals.Delete(id)
	}
	return err
}

// ask lets the auth node decide.
func (c *Checker) ask(ctx context.Context, id, token string) error {
	query := url.Values{"session_id": {id}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/v1/auth/verify?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	req.AddCookie(&http.Cookie{Name: CookieName, Value: token})
	resp, err := c.node.Process(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.CopyN(io.Discard, resp.Body, 4<<10) // read to the end, so the connection is reused

	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized:
		return ErrNotLoggedIn
	case http.StatusForbidden:
		return ErrForbidden
	}
	return fmt.Errorf("auth node answered %d to a session check", resp.StatusCode)
}
