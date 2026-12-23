// Package config loads and validates the gateway configuration.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
)

// Provider types. The type decides which API format a provider speaks.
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
	ResponseHeaderTimeoutSeconds int                 `json:"response_header_timeout_seconds"`
	MaxBodyBytes                 int64               `json:"max_body_bytes"`
	Providers                    map[string]Provider `json:"providers"`
	// Models maps a public model name to targets, tried in order.
	Models map[string][]Target `json:"models"`

	// ClientKeys are the keys callers may use. Read from GATEWAY_API_KEYS.
	ClientKeys []string `json:"-"`
}

type Provider struct {
	Type      string `json:"type"`
	BaseURL   string `json:"base_url"`
	APIKeyEnv string `json:"api_key_env"`
	APIKey    string `json:"-"`
}

type Target struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

func (c *Config) ResponseHeaderTimeout() time.Duration {
	return time.Duration(c.ResponseHeaderTimeoutSeconds) * time.Second
}

// Load reads the file at path and resolves secrets through getenv.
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
	if err := c.validate(getenv); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return c, nil
}

// validate reports every problem at once and fills in provider keys.
func (c *Config) validate(getenv func(string) string) error {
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

	for name, p := range c.Providers {
		if p.Type != OpenAI && p.Type != Anthropic {
			fail("provider %q: type must be %q or %q", name, OpenAI, Anthropic)
		}
		u, err := url.Parse(p.BaseURL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			fail("provider %q: base_url must be an http(s) URL", name)
		}
		p.BaseURL = strings.TrimRight(p.BaseURL, "/")
		if p.APIKeyEnv != "" {
			if p.APIKey = getenv(p.APIKeyEnv); p.APIKey == "" {
				fail("provider %q: environment variable %s is not set", name, p.APIKeyEnv)
			}
		}
		c.Providers[name] = p
	}

	if len(c.Models) == 0 {
		fail("at least one model is required")
	}
	for name, targets := range c.Models {
		if len(targets) == 0 {
			fail("model %q: at least one target is required", name)
		}
		var format string
		for _, t := range targets {
			p, ok := c.Providers[t.Provider]
			if !ok {
				fail("model %q: unknown provider %q", name, t.Provider)
				continue
			}
			if t.Model == "" {
				fail("model %q: target model is required", name)
			}
			if format != "" && p.Type != format {
				fail("model %q: all targets must use providers of the same type", name)
			}
			format = p.Type
		}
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
