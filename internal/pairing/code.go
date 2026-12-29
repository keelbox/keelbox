// Package pairing finds the other computer and authenticates one TLS
// connection with a short-lived invitation code.
package pairing

import (
	"crypto/rand"
	"strings"
)

// Crockford base32 leaves I, L, O and U out of generated codes.
const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

func newCode() string {
	var b [6]byte
	rand.Read(b[:])
	for i, n := range b {
		b[i] = alphabet[n&31]
	}
	return string(b[:])
}

// Parse accepts exactly six ASCII characters with an optional middle dash.
func Parse(s string) (string, bool) {
	if len(s) == 7 && s[3] == '-' {
		s = s[:3] + s[4:]
	}
	if len(s) != 6 {
		return "", false
	}
	b := []byte(s)
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			c -= 'a' - 'A'
		}
		switch c {
		case 'I', 'L':
			c = '1'
		case 'O':
			c = '0'
		}
		if strings.IndexByte(alphabet, c) < 0 {
			return "", false
		}
		b[i] = c
	}
	return string(b), true
}
