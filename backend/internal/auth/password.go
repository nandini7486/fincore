package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// argon2id parameters: the OWASP Password Storage Cheat Sheet minimum
// (19 MiB, 2 iterations, 1 lane). About 20-40 ms per hash on a laptop core.
const (
	argonMemoryKiB = 19 * 1024
	argonTime      = 2
	argonThreads   = 1
	argonKeyLen    = 32
	argonSaltLen   = 16

	// Password length bounds, in bytes. The maximum bounds hashing work for
	// a single request; the minimum follows NIST SP 800-63B for passwords
	// without composition rules.
	MinPasswordBytes = 12
	MaxPasswordBytes = 256
)

// hashSlots bounds concurrent argon2 computations: each uses 19 MiB, so a
// burst of logins cannot exhaust memory. Waiters respect their context.
var hashSlots = make(chan struct{}, 4)

func acquire(ctx context.Context) error {
	select {
	case hashSlots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func release() { <-hashSlots }

// HashPassword returns an argon2id PHC string for pw, after NFKC
// normalization. It enforces only the length and UTF-8 rules; callers
// setting a user's password use CheckPasswordPolicy with the user's
// context first (SetPassword does).
func HashPassword(ctx context.Context, pw string) (string, error) {
	if !utf8.ValidString(pw) {
		return "", weak("password must be valid UTF-8")
	}
	pw = NormalizePassword(pw)
	if len(pw) < MinPasswordBytes || len(pw) > MaxPasswordBytes {
		return "", weak("password must be %d to %d bytes long", MinPasswordBytes, MaxPasswordBytes)
	}
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	if err := acquire(ctx); err != nil {
		return "", err
	}
	defer release()
	key := argon2.IDKey([]byte(pw), salt, argonTime, argonMemoryKiB, argonThreads, argonKeyLen)
	return encodePHC(argonMemoryKiB, argonTime, argonThreads, salt, key), nil
}

func encodePHC(m uint32, t uint32, p uint8, salt, key []byte) string {
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, m, t, p, b64.EncodeToString(salt), b64.EncodeToString(key))
}

var errBadHash = errors.New("stored password hash is malformed")

// phc is a parsed argon2id hash. Parameters are bounded so a tampered row
// (m=4 GiB, t=1e9) cannot turn a login into a denial of service.
type phc struct {
	m, t      uint32
	p         uint8
	salt, key []byte
}

func parsePHC(s string) (phc, error) {
	parts := strings.Split(s, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return phc{}, errBadHash
	}
	var h phc
	var p uint32
	if n, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &h.m, &h.t, &p); err != nil || n != 3 {
		return phc{}, errBadHash
	}
	if h.m < 8*1024 || h.m > 256*1024 || h.t < 1 || h.t > 10 || p < 1 || p > 16 {
		return phc{}, errBadHash
	}
	h.p = uint8(p)
	var err error
	b64 := base64.RawStdEncoding
	if h.salt, err = b64.DecodeString(parts[4]); err != nil || len(h.salt) < 8 || len(h.salt) > 64 {
		return phc{}, errBadHash
	}
	if h.key, err = b64.DecodeString(parts[5]); err != nil || len(h.key) < 16 || len(h.key) > 64 {
		return phc{}, errBadHash
	}
	return h, nil
}

// VerifyPassword reports whether pw matches the PHC hash, in constant time
// with respect to the key. A malformed hash is an error, never a match.
func VerifyPassword(ctx context.Context, pw, hash string) (bool, error) {
	h, err := parsePHC(hash)
	if err != nil {
		return false, err
	}
	if len(pw) > 4*MaxPasswordBytes {
		return false, nil // never normalize or hash attacker-sized input
	}
	pw = NormalizePassword(pw)
	if len(pw) > MaxPasswordBytes {
		return false, nil
	}
	if err := acquire(ctx); err != nil {
		return false, err
	}
	defer release()
	key := argon2.IDKey([]byte(pw), h.salt, h.t, h.m, h.p, uint32(len(h.key)))
	return subtle.ConstantTimeCompare(key, h.key) == 1, nil
}

var (
	dummyOnce sync.Once
	dummyHash string
)

// burnDummyHash does the same work as verifying a real password, so a
// login for an unknown email or a user without a password takes as long as
// a wrong password: response time does not reveal which emails exist.
func burnDummyHash(ctx context.Context, pw string) {
	dummyOnce.Do(func() {
		salt := make([]byte, argonSaltLen)
		_, _ = rand.Read(salt)
		dummyHash = encodePHC(argonMemoryKiB, argonTime, argonThreads, salt, make([]byte, argonKeyLen))
	})
	_, _ = VerifyPassword(ctx, pw, dummyHash)
}
