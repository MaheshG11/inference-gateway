package token

import (
	"encoding/hex"
	"regexp"
	"testing"
)

func TestNew(t *testing.T) {
	form := regexp.MustCompile(`^[A-Z2-7]{26}$`)
	seen := map[string]bool{}
	for range 10_000 {
		tok := New()
		if !form.MatchString(tok) {
			t.Fatalf("unexpected form: %q", tok)
		}
		if seen[tok] {
			t.Fatalf("%q came twice", tok)
		}
		seen[tok] = true
	}
}

func TestHash(t *testing.T) {
	// The well-known SHA-256 of "abc".
	const want = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got := hex.EncodeToString(Hash("abc")); got != want {
		t.Errorf("got %s", got)
	}
}
