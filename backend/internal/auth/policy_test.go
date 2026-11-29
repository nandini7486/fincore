package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestPasswordPolicyRules(t *testing.T) {
	avoid := []string{"alice.sharma@example.com", "alice.sharma", "Alice Sharma"}
	for _, tc := range []struct {
		pw   string
		ok   bool
		rule string
	}{
		{"plum river quiet orbit", true, ""},
		{"Tr0ub4dor&3xtra", true, ""},
		{"नमस्ते-दुनिया-123", true, ""}, // non-Latin is fine
		{"short-pw-11", false, "long"},
		{strings.Repeat("x", 257), false, "long"},
		{"bad utf-8 \xff\xfe yy", false, "UTF-8"},
		{"Password1234", false, "common"},
		{"correct horse battery staple", false, "common"},
		{"CorrectHorseBatteryStaple", false, "common"},
		{"aaaaaaaaaaaa", false, "repeated"},
		{"abcabcabcabc", false, "repeated"},
		{"12121212121212", false, "repeated"},
		{"123456789012", false, "common"}, // also a sequence; the blocklist matches first
		{"234567890123", false, "sequence"},
		{"abcdefghijklm", false, "sequence"},
		{"zyxwvutsrqpon", false, "sequence"},
		{"my alice.sharma password", false, "email"},
		{"ALICE SHARMA rules ok", false, "email"},
		{"xx alice.sharma@example.com", false, "email"},
		{"alice is not enough to block", true, ""}, // "alice" alone is not an avoid entry
	} {
		t.Run(tc.pw[:min(len(tc.pw), 24)], func(t *testing.T) {
			err := CheckPasswordPolicy(tc.pw, avoid...)
			if tc.ok {
				if err != nil {
					t.Fatalf("rejected: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrWeakPassword) {
				t.Fatalf("accepted, want rejection for %q", tc.rule)
			}
			if !strings.Contains(err.Error(), tc.rule) {
				t.Fatalf("error %q does not mention %q", err, tc.rule)
			}
		})
	}
}

// NFKC: the same password in composed and decomposed form, or with
// full-width characters, is the same password.
func TestPasswordNormalization(t *testing.T) {
	ctx := context.Background()
	composed := "café au lait 2026"    // é as one code point
	decomposed := "café au lait 2026" // e + combining acute
	fullwidth := "ｃａｆé au lait 2026"   // full-width Latin letters
	h, err := HashPassword(ctx, composed)
	if err != nil {
		t.Fatal(err)
	}
	for name, pw := range map[string]string{"composed": composed, "decomposed": decomposed, "full-width": fullwidth} {
		if ok, err := VerifyPassword(ctx, pw, h); err != nil || !ok {
			t.Errorf("%s form did not verify: %v %v", name, ok, err)
		}
	}
	if ok, _ := VerifyPassword(ctx, "cafe au lait 2026", h); ok {
		t.Fatal("dropping the accent still verified: normalization is too loose")
	}
}

// Lengths are checked after normalization, so a short password cannot pass
// by being written in a form that normalizes down.
func TestLengthIsCheckedAfterNormalization(t *testing.T) {
	// U+FB01 (ﬁ ligature) is 3 bytes and normalizes to "fi" (2 bytes).
	pw := strings.Repeat("ﬁ", 5) // 15 bytes raw, 10 after NFKC
	if err := CheckPasswordPolicy(pw); err == nil {
		t.Fatal("a password 10 bytes long after normalization was accepted")
	}
}
