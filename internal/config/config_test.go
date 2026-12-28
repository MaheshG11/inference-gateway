package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func load(t *testing.T, body string, env map[string]string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path, func(k string) string { return env[k] })
}

func TestExampleConfigIsValid(t *testing.T) {
	c, err := Load("../../config.example.json", func(k string) string {
		return map[string]string{"GATEWAY_API_KEYS": "a, b"}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Chat.Nodes) != 3 {
		t.Errorf("got %d chat nodes, want 3", len(c.Chat.Nodes))
	}
	if c.Auth.URL == "" || c.Auth.SessionTTL() != 5*time.Minute || c.Auth.SessionCacheGB != 0.1 || c.ChatSessionCacheGB != 0.1 {
		t.Errorf("auth node missing or defaults lost: %+v", c.Auth)
	}
	if len(c.ClientKeys) != 2 || c.ClientKeys[1] != "b" {
		t.Errorf("keys not resolved: %+v", c)
	}
}

func TestInvalidConfigs(t *testing.T) {
	const node = `{"name":"n","url":"http://n","slots":1}`
	for name, tc := range map[string]struct{ body, want string }{
		"public without keys": {`{"listen":":8080","chat":{"nodes":[` + node + `]}}`, "GATEWAY_API_KEYS"},
		"no nodes":            {`{}`, "at least one node"},
		"no auth node":        {`{"chat":{"nodes":[` + node + `]}}`, "auth: url"},
		"same name twice":     {`{"chat":{"nodes":[` + node + `,` + node + `]}}`, "unique"},
		"negative waiting":    {`{"chat":{"max_waiting":-1,"nodes":[` + node + `]}}`, "max_waiting"},
		"unknown field":       {`{"lisen":"x"}`, "unknown field"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := load(t, tc.body, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}
