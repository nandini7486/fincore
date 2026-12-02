package auth

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func testSigner(t *testing.T) (*Signer, *time.Time) {
	t.Helper()
	key, err := GenerateSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	s.WithClock(func() time.Time { return now })
	return s, &now
}

func TestIssueAndVerify(t *testing.T) {
	s, _ := testSigner(t)
	tok, exp, err := s.Issue("user-1", 3, "7d2c8f0e-0000-4000-8000-000000000001")
	if err != nil {
		t.Fatal(err)
	}
	if exp.Sub(s.now()) != AccessTokenTTL {
		t.Fatalf("expiry %v, want now + %v", exp, AccessTokenTTL)
	}
	got, err := s.Verify(tok)
	if err != nil || got != (Access{UserID: "user-1", Ver: 3, SessionID: "7d2c8f0e-0000-4000-8000-000000000001"}) {
		t.Fatalf("Verify = %+v %v", got, err)
	}
	// Two tokens for the same user differ (unique jti).
	tok2, _, _ := s.Issue("user-1", 3, "7d2c8f0e-0000-4000-8000-000000000001")
	if tok2 == tok {
		t.Fatal("two tokens are identical")
	}
}

func TestExpiryAndLeeway(t *testing.T) {
	s, now := testSigner(t)
	tok, _, _ := s.Issue("user-1", 1, "7d2c8f0e-0000-4000-8000-000000000001")
	*now = now.Add(AccessTokenTTL + 29*time.Second) // inside the 30s leeway
	if _, err := s.Verify(tok); err != nil {
		t.Fatalf("within leeway: %v", err)
	}
	*now = now.Add(2 * time.Second) // 31s past expiry
	if _, err := s.Verify(tok); err == nil {
		t.Fatal("expired token accepted")
	}
}

func TestIssuedInTheFutureIsRejected(t *testing.T) {
	s, now := testSigner(t)
	*now = now.Add(time.Hour)
	tok, _, _ := s.Issue("user-1", 1, "7d2c8f0e-0000-4000-8000-000000000001")
	*now = now.Add(-time.Hour)
	if _, err := s.Verify(tok); err == nil {
		t.Fatal("a token issued an hour in the future was accepted")
	}
}

// b64 helpers for hand-crafting hostile tokens.
func seg(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

func validClaims(now time.Time) map[string]any {
	return map[string]any{
		"iss": jwtIssuer, "sub": "user-1", "aud": []string{jwtAudience}, "ver": 1, "sid": "7d2c8f0e-0000-4000-8000-000000000001",
		"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(time.Minute).Unix(), "jti": "x",
	}
}

// The classic JWT attacks: each must be rejected.
func TestHostileTokens(t *testing.T) {
	s, now := testSigner(t)
	good, _, _ := s.Issue("user-1", 1, "7d2c8f0e-0000-4000-8000-000000000001")
	parts := strings.Split(good, ".")

	sign := func(header, claims map[string]any, key ed25519.PrivateKey) string {
		in := seg(header) + "." + seg(claims)
		return in + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(in)))
	}
	_, otherKey, _ := ed25519.GenerateKey(nil)
	hdr := map[string]any{"alg": "EdDSA", "typ": "JWT", "kid": s.KeyID()}

	// alg confusion: HS256 signed with the public key as the HMAC secret.
	hsIn := seg(map[string]any{"alg": "HS256", "typ": "JWT", "kid": s.KeyID()}) + "." + seg(validClaims(*now))
	mac := hmac.New(sha256.New, s.pub)
	mac.Write([]byte(hsIn))
	hsToken := hsIn + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	with := func(k string, v any) map[string]any {
		c := validClaims(*now)
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
		return c
	}
	for name, tok := range map[string]string{
		"alg none":              seg(map[string]any{"alg": "none", "typ": "JWT"}) + "." + seg(validClaims(*now)) + ".",
		"alg none, kid":         seg(map[string]any{"alg": "none", "kid": s.KeyID()}) + "." + seg(validClaims(*now)) + ".",
		"HS256 with public key": hsToken,
		"signed by another key": sign(hdr, validClaims(*now), otherKey),
		"wrong kid":             sign(map[string]any{"alg": "EdDSA", "kid": "deadbeefdeadbeef"}, validClaims(*now), s.priv),
		"no kid":                sign(map[string]any{"alg": "EdDSA"}, validClaims(*now), s.priv),
		"payload swapped":       parts[0] + "." + seg(with("sub", "admin-user")) + "." + parts[2],
		"signature stripped":    parts[0] + "." + parts[1] + ".",
		"wrong issuer":          sign(hdr, with("iss", "evil"), s.priv),
		"wrong audience":        sign(hdr, with("aud", []string{"other-api"}), s.priv),
		"no audience":           sign(hdr, with("aud", nil), s.priv),
		"no expiry":             sign(hdr, with("exp", nil), s.priv),
		"not yet valid":         sign(hdr, with("nbf", now.Add(time.Hour).Unix()), s.priv),
		"no subject":            sign(hdr, with("sub", nil), s.priv),
		"version zero":          sign(hdr, with("ver", 0), s.priv),
		"version as string":     sign(hdr, with("ver", "1"), s.priv),
		"no session":            sign(hdr, with("sid", nil), s.priv),
		"empty session":         sign(hdr, with("sid", ""), s.priv),
		"two segments":          parts[0] + "." + parts[1],
		"four segments":         good + ".x",
		"garbage":               "not.a.jwt",
		"empty":                 "",
		"api token shape":       "fct_" + strings.Repeat("a", 43),
		"huge":                  strings.Repeat("a", 100_000),
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := s.Verify(tok); err == nil {
				t.Fatalf("hostile token accepted as %+v", got)
			}
		})
	}
}

func TestSignerKey(t *testing.T) {
	for _, bad := range []string{"", "short", base64.StdEncoding.EncodeToString(make([]byte, 31)), base64.StdEncoding.EncodeToString(make([]byte, 64))} {
		if _, err := NewSigner(bad); err == nil {
			t.Errorf("NewSigner(%q) accepted", bad)
		}
	}
	key, _ := GenerateSigningKey()
	a, _ := NewSigner(key)
	b, _ := NewSigner(key)
	if a.KeyID() != b.KeyID() || len(a.KeyID()) != 16 {
		t.Fatalf("key id not stable: %s %s", a.KeyID(), b.KeyID())
	}
	tok, _, _ := a.Issue("u", 1, "7d2c8f0e-0000-4000-8000-000000000001")
	if _, err := b.Verify(tok); err != nil {
		t.Fatalf("same key, other instance: %v", err)
	}
	other, _ := GenerateSigningKey()
	c, _ := NewSigner(other)
	if _, err := c.Verify(tok); err == nil {
		t.Fatal("a token verified under a different key")
	}
	_ = jwt.SigningMethodEdDSA
}

// The public key verifies tokens and is the key the AI service is given:
// it must match the private key, and derive the same key id.
func TestPublicKey(t *testing.T) {
	s, _ := testSigner(t)
	raw, err := base64.StdEncoding.DecodeString(s.PublicKey())
	if err != nil || len(raw) != ed25519.PublicKeySize {
		t.Fatalf("public key %q: %v", s.PublicKey(), err)
	}
	tok, _, _ := s.Issue("u", 1, "7d2c8f0e-0000-4000-8000-000000000001")
	parts := strings.Split(tok, ".")
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	if !ed25519.Verify(ed25519.PublicKey(raw), []byte(parts[0]+"."+parts[1]), sig) {
		t.Fatal("a token does not verify under PublicKey()")
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:8]); got != s.KeyID() {
		t.Fatalf("key id from public key %s != signer key id %s", got, s.KeyID())
	}
}
