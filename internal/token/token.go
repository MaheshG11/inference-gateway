// Package token makes the random secrets that stand for a login or a chat session.
package token

import (
	"crypto/rand"
	"crypto/sha256"
)

// New returns a token that cannot be guessed: 26 letters and digits holding 130
// random bits. It is safe to use in cookies and URLs as it is.
func New() string { return rand.Text() }

// Hash returns what to store instead of the token, so that someone who reads the
// database cannot log in with it. The same token always gives the same hash, which
// makes it possible to look a token up. Being fast is fine here, unlike for
// passwords: nobody can try out 2^130 tokens.
func Hash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
