package auth

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// NormalizePassword applies Unicode NFKC normalization (NIST SP 800-63B
// §5.1.1.2), so the same password typed on different keyboards or systems
// ("é" as one code point or as "e" + combining accent) hashes the same.
// It is applied when setting AND when verifying a password.
func NormalizePassword(pw string) string { return norm.NFKC.String(pw) }

// commonLongPasswords are passwords long enough to pass the length rule but
// common enough to be in every guessing list. Compared lower-cased, with and
// without spaces. Shorter common passwords already fail the length rule.
var commonLongPasswords = map[string]bool{}

func init() {
	for _, p := range []string{
		"password1234", "password12345", "password123456", "passwordpassword", "password!password",
		"123456789012", "1234567890123", "12345678901234", "1234567890qwerty", "qwerty123456",
		"qwertyuiop12", "qwertyuiop123", "qwertyuiopasdf", "1q2w3e4r5t6y", "1qaz2wsx3edc",
		"zaq12wsxcde3", "asdfghjkl123", "iloveyou1234", "iloveyouiloveyou", "welcome12345",
		"welcome123456", "letmein12345", "administrator", "administrator1", "changeme1234",
		"abc123456789", "abcd12345678", "football1234", "baseball1234", "sunshine1234",
		"princess1234", "trustno1trustno1", "monkey123456", "dragon123456", "superman1234",
		"correcthorsebatterystaple", "fincore12345", "fincorefincore", "fincorepassword",
	} {
		commonLongPasswords[p] = true
	}
}

// ErrWeakPassword matches every password-policy failure (errors.Is).
var ErrWeakPassword = errors.New("password does not meet the policy")

// PolicyError is a password-policy failure. Reason says which rule failed
// and is safe to show the user.
type PolicyError struct{ Reason string }

func (e *PolicyError) Error() string        { return ErrWeakPassword.Error() + ": " + e.Reason }
func (e *PolicyError) Is(target error) bool { return target == ErrWeakPassword }

func weak(format string, a ...any) error {
	return &PolicyError{Reason: fmt.Sprintf(format, a...)}
}

// CheckPasswordPolicy reports whether pw may be set as a password. avoid
// lists strings the password must not contain (the user's email, its local
// part and their name); entries shorter than 4 characters are ignored.
//
// The rules follow NIST SP 800-63B: a length range, a blocklist and
// context-specific words, and no composition rules ("one digit, one symbol"),
// which make passwords harder to remember without making them stronger.
func CheckPasswordPolicy(pw string, avoid ...string) error {
	if !utf8.ValidString(pw) {
		return weak("password must be valid UTF-8")
	}
	pw = NormalizePassword(pw)
	if len(pw) < MinPasswordBytes || len(pw) > MaxPasswordBytes {
		return weak("password must be %d to %d bytes long", MinPasswordBytes, MaxPasswordBytes)
	}
	lower := strings.ToLower(pw)
	if commonLongPasswords[lower] || commonLongPasswords[strings.ReplaceAll(lower, " ", "")] {
		return weak("this password is too common")
	}
	if isRepetitive(lower) {
		return weak("password must not be one repeated character or pattern")
	}
	if isSequence(lower) {
		return weak("password must not be a simple sequence such as 123456789012 or abcdefghijkl")
	}
	for _, a := range avoid {
		a = strings.ToLower(strings.TrimSpace(a))
		if utf8.RuneCountInString(a) >= 4 && strings.Contains(lower, a) {
			return weak("password must not contain your email address or name")
		}
	}
	return nil
}

// isRepetitive reports whether s is one short unit (1-4 runes) repeated,
// such as "aaaaaaaaaaaa" or "abcabcabcabc".
func isRepetitive(s string) bool {
	r := []rune(s)
	for unit := 1; unit <= 4 && unit < len(r); unit++ {
		if len(r)%unit != 0 {
			continue
		}
		same := true
		for i := unit; i < len(r) && same; i++ {
			same = r[i] == r[i%unit]
		}
		if same {
			return true
		}
	}
	return false
}

// isSequence reports whether every rune is one more (or one less) than the
// previous: "123456789012" counts, wrapping 9 -> 0.
func isSequence(s string) bool {
	r := []rune(s)
	step := func(a, b rune) int {
		switch {
		case b == a+1 || (a == '9' && b == '0'):
			return 1
		case b == a-1 || (a == '0' && b == '9'):
			return -1
		}
		return 0
	}
	dir := step(r[0], r[1])
	if dir == 0 {
		return false
	}
	for i := 2; i < len(r); i++ {
		if step(r[i-1], r[i]) != dir {
			return false
		}
	}
	return true
}
