// Package password turns passwords into hashes that are safe to store, and checks
// passwords against them.
package password

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// MinLen is the fewest characters a new password may have.
const MinLen = 8

var ErrTooShort = fmt.Errorf("password must have at least %d characters", MinLen)

var errBadHash = errors.New("password: stored hash is not valid")

// params is how much work one hash takes. More work makes guessing slower, for an
// attacker who has the hashes and for our own login.
type params struct {
	memory  uint32 // KiB
	time    uint32 // passes over the memory
	threads uint8
}

// current is used for new hashes. It is the minimum OWASP advises for argon2id.
// It can be raised at any time: a stored hash holds the params it was made with.
var current = params{memory: 19 << 10, time: 2, threads: 1}

const (
	saltLen = 16
	keyLen  = 32
)

// running has one slot per CPU. More hashes at once would not finish sooner, but
// each takes 19 MiB, so a burst of logins could use up the memory.
var running = make(chan struct{}, runtime.GOMAXPROCS(0))

// Hash returns the text to store for a new password. The same password gives a
// different text each time. It waits for a free CPU slot until ctx ends.
func Hash(ctx context.Context, password string) (string, error) {
	if utf8.RuneCountInString(password) < MinLen {
		return "", ErrTooShort
	}
	salt := make([]byte, saltLen)
	rand.Read(salt) // never fails: Go stops the program if there is no randomness
	key, err := derive(ctx, password, salt, current)
	if err != nil {
		return "", err
	}
	return encode(current, salt, key), nil
}

// Matches reports whether hash was made from password. An error means that it
// could not be checked, not that the password is wrong.
func Matches(ctx context.Context, password, hash string) (bool, error) {
	p, salt, want, err := decode(hash)
	if err != nil {
		return false, err
	}
	got, err := derive(ctx, password, salt, p)
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// Pretend takes as long as Matches. Call it when there is no user to check, so that
// the time does not reveal that.
func Pretend(ctx context.Context, password string) error {
	_, err := derive(ctx, password, make([]byte, saltLen), current)
	return err
}

// derive does the slow work.
func derive(ctx context.Context, password string, salt []byte, p params) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err // select picks at random if a slot is free too
	}
	select {
	case running <- struct{}{}:
		defer func() { <-running }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return argon2.IDKey([]byte(password), salt, p.time, p.memory, p.threads, keyLen), nil
}

var b64 = base64.RawStdEncoding.Strict()

const paramFormat = "m=%d,t=%d,p=%d"

// encode writes the usual argon2 text form, which other tools can read too:
// $argon2id$v=19$m=19456,t=2,p=1$salt$key
func encode(p params, salt, key []byte) string {
	return fmt.Sprintf("$argon2id$v=%d$"+paramFormat+"$%s$%s", argon2.Version,
		p.memory, p.time, p.threads, b64.EncodeToString(salt), b64.EncodeToString(key))
}

// decode reads what encode wrote. Its error does not contain the hash.
func decode(hash string) (p params, salt, key []byte, err error) {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return p, nil, nil, errBadHash
	}
	if _, err := fmt.Sscanf(parts[3], paramFormat, &p.memory, &p.time, &p.threads); err != nil {
		return p, nil, nil, errBadHash
	}
	// argon2 panics on zeros, and huge values would hang the login.
	if p.time < 1 || p.time > 100 || p.threads < 1 || p.memory > 1<<20 {
		return p, nil, nil, errBadHash
	}
	salt, saltErr := b64.DecodeString(parts[4])
	key, keyErr := b64.DecodeString(parts[5])
	if saltErr != nil || keyErr != nil || len(salt) < 8 || len(key) != keyLen {
		return p, nil, nil, errBadHash
	}
	return p, salt, key, nil
}
