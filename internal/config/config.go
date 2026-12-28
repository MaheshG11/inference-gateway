// Package config loads and validates the gateway configuration.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

// API formats. The format decides what an error response looks like.
const (
	OpenAI    = "openai"
	Anthropic = "anthropic"
)

type Config struct {
	Listen string `json:"listen"`
	// MetricsListen serves /metrics, without authentication, on its own
	// address so it is not exposed with the public API. Empty disables it.
	MetricsListen string `json:"metrics_listen"`
	// ResponseHeaderTimeoutSeconds bounds the wait for an upstream to start
	// responding. It does not limit how long a stream may run.
	ResponseHeaderTimeoutSeconds int   `json:"response_header_timeout_seconds"`
	MaxBodyBytes                 int64 `json:"max_body_bytes"`
	// Chat is the pool of nodes that answer chat requests.
	Chat Pool `json:"chat"`
	Auth Auth `json:"auth"`
	// ChatSessionCacheGB limits the memory for remembering who owns each chat session.
	ChatSessionCacheGB float64 `json:"chat_session_cache_gb"`

	// ClientKeys are the keys callers may use. Read from GATEWAY_API_KEYS.
	ClientKeys []string `json:"-"`
}

// Pool is a group of nodes behind one load balancer. Any node may get any of
// the pool's requests, so they must all be able to serve the same ones.
type Pool struct {
	// MaxWaiting is how many requests may wait while every node is busy.
	MaxWaiting int    `json:"max_waiting"`
	Nodes      []Node `json:"nodes"`
}

type Node struct {
	Name string `json:"name"`
	URL  string `json:"url"` // without /v1: the client's path is appended
	// Slots is how many requests the node handles at the same time.
	Slots int `json:"slots"`
}

// Auth is the one node that handles sign-up and logins.
type Auth struct {
	URL string `json:"url"` // without /v1, like Node.URL
	// SessionTTLSeconds is how long the node's yes to a login is used
	// before it is asked again, and so how long blocking a user can take.
	SessionTTLSeconds int `json:"session_ttl_seconds"`
	// SessionCacheGB limits the memory for remembering logins.
	SessionCacheGB float64 `json:"session_cache_gb"`
}

func (a Auth) SessionTTL() time.Duration { return time.Duration(a.SessionTTLSeconds) * time.Second }

func (c *Config) ResponseHeaderTimeout() time.Duration {
	return time.Duration(c.ResponseHeaderTimeoutSeconds) * time.Second
}

// Load reads the file at path and reads the client keys through getenv.
func Load(path string, getenv func(string) string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	c := &Config{
		Listen:                       "127.0.0.1:8080",
		MetricsListen:                "127.0.0.1:9091",
		ResponseHeaderTimeoutSeconds: 600,
		MaxBodyBytes:                 32 << 20,
		Auth:                         Auth{SessionTTLSeconds: 300, SessionCacheGB: 0.1},
		ChatSessionCacheGB:           0.1,
	}
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	for _, k := range strings.Split(getenv("GATEWAY_API_KEYS"), ",") {
		if k = strings.TrimSpace(k); k != "" {
			c.ClientKeys = append(c.ClientKeys, k)
		}
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return c, nil
}

// validate reports every problem at once. Node URLs and slots are checked when
// the workers are created, and the session settings by the session package.
func (c *Config) validate() error {
	var errs []error
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if c.ResponseHeaderTimeoutSeconds <= 0 {
		fail("response_header_timeout_seconds must be positive")
	}
	if c.MaxBodyBytes <= 0 {
		fail("max_body_bytes must be positive")
	}
	if len(c.ClientKeys) == 0 && !isLoopback(c.Listen) {
		fail("GATEWAY_API_KEYS must be set when listening on non-loopback address %q", c.Listen)
	}

	if len(c.Chat.Nodes) == 0 {
		fail("chat: at least one node is required")
	}
	if c.Chat.MaxWaiting < 0 {
		fail("chat: max_waiting must not be negative")
	}
	if c.Auth.URL == "" {
		fail("auth: url is required")
	}
	seen := map[string]bool{}
	for _, n := range c.Chat.Nodes {
		if n.Name == "" || seen[n.Name] {
			fail("chat: node names must be set and unique, got %q", n.Name)
		}
		seen[n.Name] = true
	}
	return errors.Join(errs...)
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}
