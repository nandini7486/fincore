// Package ids creates identifiers and validates those that arrive from clients.
package ids

import (
	"crypto/rand"
	"fmt"
)

// New returns a random (version 4) UUID in canonical lower-case form.
func New() string {
	var b [16]byte
	_, _ = rand.Read(b[:])  // never fails (crypto/rand panics instead)
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// IsUUID reports whether s is a canonical UUID (8-4-4-4-12 hex digits).
// Handlers check IDs before querying so malformed values never reach
// PostgreSQL, which would reject them with an error.
func IsUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}
