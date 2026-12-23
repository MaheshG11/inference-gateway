package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		return map[string]string{"ANTHROPIC_API_KEY": "secret", "GATEWAY_API_KEYS": "a, b"}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.Providers["anthropic"].APIKey != "secret" || len(c.ClientKeys) != 2 || c.ClientKeys[1] != "b" {
		t.Errorf("keys not resolved: %+v", c)
	}
}

func TestInvalidConfigs(t *testing.T) {
	const providers = `"providers":{"o":{"type":"openai","base_url":"http://o"},"a":{"type":"anthropic","base_url":"http://a"}}`
	for name, tc := range map[string]struct{ body, want string }{
		"public without keys": {`{"listen":":8080",` + providers + `,"models":{"m":[{"provider":"o","model":"x"}]}}`, "GATEWAY_API_KEYS"},
		"unknown provider":    {`{` + providers + `,"models":{"m":[{"provider":"z","model":"x"}]}}`, "unknown provider"},
		"mixed formats":       {`{` + providers + `,"models":{"m":[{"provider":"o","model":"x"},{"provider":"a","model":"x"}]}}`, "same type"},
		"missing key":         {`{"providers":{"o":{"type":"openai","base_url":"http://o","api_key_env":"NOPE"}},"models":{"m":[{"provider":"o","model":"x"}]}}`, "NOPE is not set"},
		"unknown field":       {`{"lisen":"x"}`, "unknown field"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := load(t, tc.body, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}
