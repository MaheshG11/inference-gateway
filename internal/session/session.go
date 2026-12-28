// Package session finds out which user is logged in, and whether a chat session is
// theirs. The auth node knows the logins and the chat nodes know the chat sessions;
// Checker and Chats remember their answers.
package session

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"inference-gateway/internal/cache"
	"inference-gateway/internal/worker"
)

const (
	// CookieName is the cookie that holds the user's token. The auth node sets it.
	CookieName = "user_token"
	// UserHeader tells a chat node which user is asking. Only the gateway may set it.
	UserHeader = "X-User-Id"
)

// ErrNotLoggedIn refuses a request. Any other error from Check means that the auth
// node could not be asked.
var ErrNotLoggedIn = errors.New("user is not logged in")

const (
	maxUserID = 64 // a UUID has 36
	// entrySize is about what one cached login or chat session takes.
	entrySize = 256
)

// tokenHash is the cache key, so that memory holds no usable tokens.
type tokenHash [sha256.Size]byte

// login is a yes from the auth node.
type login struct {
	userID string
	until  time.Time // when to ask again
}

// Checker checks logins. It is safe for concurrent use.
type Checker struct {
	node   *worker.Worker
	ttl    time.Duration
	logins *cache.Cache[tokenHash, login]
}

// New returns a Checker that asks node, which must forward the Cookie header. A
// login is used for ttl, or until it expires if that is sooner, before node is asked
// again. So ttl is also how long a user can go on after being blocked. cacheGB limits
// the memory used.
func New(node *worker.Worker, cacheGB float64, ttl time.Duration) (*Checker, error) {
	if node == nil {
		return nil, errors.New("session: auth node is required")
	}
	if ttl <= 0 {
		return nil, errors.New("session: ttl must be positive")
	}
	logins, err := cache.New[tokenHash, login](cacheGB, entrySize)
	if err != nil {
		return nil, fmt.Errorf("session: %w", err)
	}
	return &Checker{node: node, ttl: ttl, logins: logins}, nil
}

// Check returns the ID of the user that token belongs to.
func (c *Checker) Check(ctx context.Context, token string) (userID string, err error) {
	if token == "" {
		return "", ErrNotLoggedIn
	}
	key := tokenHash(sha256.Sum256([]byte(token)))
	if saved, ok := c.logins.Get(key); ok && time.Now().Before(saved.until) {
		return saved.userID, nil // saved.until stays the same: only the auth node can extend it
	}

	// Taken before asking, so a slow answer does not make the login last longer.
	asked := time.Now()
	userID, left, err := c.ask(ctx, token)
	switch {
	case err == nil:
		c.logins.Put(key, login{userID: userID, until: asked.Add(min(c.ttl, left))})
	case errors.Is(err, ErrNotLoggedIn):
		c.logins.Delete(key)
	}
	return userID, err
}

// Forget makes the next Check of token ask the auth node again.
func (c *Checker) Forget(token string) {
	c.logins.Delete(sha256.Sum256([]byte(token)))
}

// ask lets the auth node decide. It also returns how long the login still lasts.
func (c *Checker) ask(ctx context.Context, token string) (userID string, left time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/v1/auth/verify", nil)
	if err != nil {
		return "", 0, err
	}
	req.AddCookie(&http.Cookie{Name: CookieName, Value: token})
	resp, err := c.node.Process(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10)) // to the end, so the connection is reused
	if err != nil {
		return "", 0, fmt.Errorf("read the auth node's answer: %w", err)
	}

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return "", 0, ErrNotLoggedIn
	default:
		return "", 0, fmt.Errorf("auth node answered %d to a login check", resp.StatusCode)
	}
	a, err := readAnswer(body)
	// The limits keep a wrong number from overflowing. Without a number the login
	// counts for this request only.
	seconds := min(max(a.ExpiresIn, 0), 1<<31)
	return a.UserID, time.Duration(seconds) * time.Second, err
}

// Answer is what a node says with status 200 when asked about a login or a chat
// session.
type Answer struct {
	UserID string `json:"user_id"`
	// ExpiresIn is how many seconds a login still lasts. It is not a time of day,
	// because the clocks of the two machines can differ.
	ExpiresIn int64 `json:"expires_in,omitempty"`
}

func readAnswer(body []byte) (Answer, error) {
	var a Answer
	if json.Unmarshal(body, &a) != nil || a.UserID == "" || len(a.UserID) > maxUserID {
		return Answer{}, errors.New("node did not name the user")
	}
	return a, nil
}
