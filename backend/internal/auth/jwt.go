package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	jwtIssuer   = "fincore"
	jwtAudience = "fincore-api"
	// AccessTokenTTL is how long an access token is valid. Short, because
	// a stolen one is usable until it expires or its session ends.
	AccessTokenTTL = 15 * time.Minute
	clockLeeway    = 30 * time.Second
)

// Signer issues and verifies Ed25519-signed (EdDSA) JWT access tokens.
// Ed25519 rather than HMAC: another service (the V2 AI service) can verify
// tokens with the public key alone, without being able to mint them.
type Signer struct {
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
	kid  string
	now  func() time.Time
}

// AccessClaims are the claims in a FinCore access token. Role is not
// included: it is read from the database on every request, so a role change
// applies at once.
type AccessClaims struct {
	jwt.RegisteredClaims
	// Ver must equal users.auth_version; bumping it revokes every
	// outstanding access token for the user.
	Ver int `json:"ver"`
	// Sid is the session (refresh token family). Signing out ends the
	// session, and with it every access token that carries its ID.
	Sid string `json:"sid"`
}

// Access is what a verified access token says.
type Access struct {
	UserID    string
	Ver       int
	SessionID string
}

// NewSigner builds a signer from a base64-encoded 32-byte Ed25519 seed
// (JWT_SIGNING_KEY). Generate one with GenerateSigningKey.
func NewSigner(seedB64 string) (*Signer, error) {
	seed, err := base64.StdEncoding.DecodeString(seedB64)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("JWT signing key must be %d bytes, base64-encoded", ed25519.SeedSize)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	sum := sha256.Sum256(pub)
	return &Signer{priv: priv, pub: pub, kid: hex.EncodeToString(sum[:8]), now: time.Now}, nil
}

// GenerateSigningKey returns a new random seed for JWT_SIGNING_KEY.
func GenerateSigningKey() (string, error) {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(seed), nil
}

// PublicKey returns the base64 Ed25519 public key, for services that verify
// access tokens but must not be able to mint them (the AI service, ADR 0011).
func (s *Signer) PublicKey() string { return base64.StdEncoding.EncodeToString(s.pub) }

// WithClock replaces the time source (tests).
func (s *Signer) WithClock(now func() time.Time) *Signer {
	s.now = now
	return s
}

// KeyID identifies the signing key (first 8 bytes of SHA-256 of the public key).
func (s *Signer) KeyID() string { return s.kid }

// Issue returns a signed access token for the user and its expiry.
func (s *Signer) Issue(userID string, ver int, sessionID string) (string, time.Time, error) {
	now := s.now()
	exp := now.Add(AccessTokenTTL)
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", time.Time{}, err
	}
	claims := AccessClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    jwtIssuer,
			Subject:   userID,
			Audience:  jwt.ClaimStrings{jwtAudience},
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
			ID:        hex.EncodeToString(jti),
		},
		Ver: ver,
		Sid: sessionID,
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	tok.Header["kid"] = s.kid
	signed, err := tok.SignedString(s.priv)
	return signed, exp, err
}

var errBadAccessToken = errors.New("invalid access token")

// Verify checks signature, algorithm, key ID, issuer, audience and time
// claims, and returns what the token says. Any failure is
// errBadAccessToken (details are not shown to clients).
func (s *Signer) Verify(token string) (Access, error) {
	var claims AccessClaims
	_, err := jwt.ParseWithClaims(token, &claims,
		func(t *jwt.Token) (any, error) {
			// Second layer behind WithValidMethods: only EdDSA, ever.
			if _, ok := t.Method.(*jwt.SigningMethodEd25519); !ok {
				return nil, errors.New("unexpected signing method")
			}
			if kid, _ := t.Header["kid"].(string); kid != s.kid {
				return nil, errors.New("unknown key id")
			}
			return s.pub, nil
		},
		jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
		jwt.WithIssuer(jwtIssuer),
		jwt.WithAudience(jwtAudience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(clockLeeway),
		jwt.WithTimeFunc(s.now),
		jwt.WithStrictDecoding(),
	)
	if err != nil {
		return Access{}, fmt.Errorf("%w: %v", errBadAccessToken, err)
	}
	if claims.Subject == "" || claims.Ver < 1 || claims.Sid == "" {
		return Access{}, errBadAccessToken
	}
	return Access{UserID: claims.Subject, Ver: claims.Ver, SessionID: claims.Sid}, nil
}
