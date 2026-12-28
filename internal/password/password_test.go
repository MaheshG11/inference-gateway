package password

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestHashAndMatches(t *testing.T) {
	ctx := t.Context()
	const pw = "correct horse"
	first, err := Hash(ctx, pw)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Hash(ctx, pw)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Error("the same password gave the same hash twice: no random salt")
	}
	if !strings.HasPrefix(first, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Errorf("unexpected form: %s", first)
	}
	for try, want := range map[string]bool{pw: true, "Correct horse": false, pw + " ": false, "": false} {
		if got, err := Matches(ctx, try, first); got != want || err != nil {
			t.Errorf("Matches(%q) = %v, %v; want %v", try, got, err, want)
		}
	}
}

// The expected hash comes from the reference argon2 tests, not from this package.
func TestMatchesReferenceHash(t *testing.T) {
	const hash = "$argon2id$v=19$m=65536,t=2,p=1$c29tZXNhbHQ$CTFhFdXPJO1aFaMaO6Mm5c8y7cJHAph8ArZWb2GRPPc"
	if ok, err := Matches(t.Context(), "password", hash); !ok || err != nil {
		t.Errorf("got %v, %v", ok, err)
	}
}

func TestHashLength(t *testing.T) {
	if _, err := Hash(t.Context(), "1234567"); !errors.Is(err, ErrTooShort) {
		t.Errorf("7 characters: %v", err)
	}
	if _, err := Hash(t.Context(), "ééééééé"); !errors.Is(err, ErrTooShort) {
		t.Errorf("7 characters in 14 bytes: %v", err)
	}
	if _, err := Hash(t.Context(), "12345678"); err != nil {
		t.Errorf("8 characters: %v", err)
	}
}

func TestMatchesBadHash(t *testing.T) {
	const salt, key = "c29tZXNhbHQ", "CTFhFdXPJO1aFaMaO6Mm5c8y7cJHAph8ArZWb2GRPPc"
	for name, hash := range map[string]string{
		"empty":         "",
		"plain text":    "password",
		"other kind":    "$argon2i$v=19$m=64,t=1,p=1$" + salt + "$" + key,
		"other version": "$argon2id$v=16$m=64,t=1,p=1$" + salt + "$" + key,
		"zero time":     "$argon2id$v=19$m=64,t=0,p=1$" + salt + "$" + key,
		"zero threads":  "$argon2id$v=19$m=64,t=1,p=0$" + salt + "$" + key,
		"huge time":     "$argon2id$v=19$m=64,t=4000000000,p=1$" + salt + "$" + key,
		"huge memory":   "$argon2id$v=19$m=4000000000,t=1,p=1$" + salt + "$" + key,
		"no key":        "$argon2id$v=19$m=64,t=1,p=1$" + salt + "$",
		"cut key":       "$argon2id$v=19$m=64,t=1,p=1$" + salt + "$" + key[:20],
		"bad salt":      "$argon2id$v=19$m=64,t=1,p=1$!!!$" + key,
	} {
		ok, err := Matches(t.Context(), "password", hash)
		if ok || !errors.Is(err, errBadHash) {
			t.Errorf("%s: got %v, %v", name, ok, err)
		}
	}
}

func TestWaitsForSlot(t *testing.T) {
	for range cap(running) {
		running <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := Hash(ctx, "long enough")
	for range cap(running) {
		<-running
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("all slots taken: got %v, want a timeout", err)
	}

	if _, err := Hash(t.Context(), "long enough"); err != nil {
		t.Fatal(err)
	}
	if len(running) != 0 {
		t.Errorf("%d slots were not given back", len(running))
	}
}

func TestPretendDoesTheWork(t *testing.T) {
	start := time.Now()
	if _, err := Hash(t.Context(), "long enough"); err != nil {
		t.Fatal(err)
	}
	hash := time.Since(start)
	start = time.Now()
	if err := Pretend(t.Context(), "x"); err != nil {
		t.Fatal(err)
	}
	if pretend := time.Since(start); pretend < hash/4 {
		t.Errorf("Pretend took %v, but Hash %v", pretend, hash)
	}
}

func BenchmarkHash(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		Hash(b.Context(), "correct horse")
	}
}
