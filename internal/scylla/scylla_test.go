package scylla

import (
	"testing"
	"time"
)

func TestBadInput(t *testing.T) {
	nowhere := []string{"127.0.0.1:1"}
	if _, err := Connect(nil, "chat"); err == nil {
		t.Error("no error without hosts")
	}
	for _, name := range []string{"", "Chat", "a b", "a;drop keyspace b", "1a"} {
		if _, err := Connect(nowhere, name); err == nil {
			t.Errorf("Connect took the name %q", name)
		}
		if err := CreateKeyspace(t.Context(), nowhere, name, 1); err == nil {
			t.Errorf("CreateKeyspace took the name %q", name)
		}
	}
	if err := CreateKeyspace(t.Context(), nowhere, "chat", 0); err == nil {
		t.Error("no error for 0 copies")
	}
}

func TestNoClusterFailsSoon(t *testing.T) {
	start := time.Now()
	if _, err := Connect([]string{"127.0.0.1:1"}, "chat"); err == nil {
		t.Error("connected to nothing")
	}
	if d := time.Since(start); d > connectTimeout+time.Second {
		t.Errorf("took %v", d)
	}
}
