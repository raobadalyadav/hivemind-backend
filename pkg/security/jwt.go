// Package security provides JWT issuing/verification and password hashing
// shared by every service that needs to authenticate a user.
package security

import (
	"errors"
	"slices"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// Every token names who issued it and who it is for, and carries a unique id (jti).
const (
	tokenIssuer   = "hivemind"
	tokenAudience = "hivemind-api"
)

// StaffTokenTTL is how long a token that passed two-factor lives; it is never refreshed, staff sign in again.
const StaffTokenTTL = 8 * time.Hour

var ErrInvalidToken = errors.New("security: invalid token")

type Claims struct {
	UserID string `json:"user_id"`
	Role   string `json:"role"`
	// MFA is true only for tokens issued after a staff member entered a valid authenticator code.
	MFA bool `json:"mfa,omitempty"`
	jwt.RegisteredClaims
}

type TokenIssuer struct {
	secret []byte
	ttl    time.Duration
}

func NewTokenIssuer(secret string, ttl time.Duration) *TokenIssuer {
	return &TokenIssuer{secret: []byte(secret), ttl: ttl}
}

func (i *TokenIssuer) Issue(userID, role string) (string, time.Time, error) {
	return i.issue(userID, role, false, i.ttl)
}

// IssueStaff issues the short-lived token that unlocks the admin surface (see StaffTokenTTL).
func (i *TokenIssuer) IssueStaff(userID, role string) (string, time.Time, error) {
	return i.issue(userID, role, true, StaffTokenTTL)
}

func (i *TokenIssuer) issue(userID, role string, mfa bool, ttl time.Duration) (string, time.Time, error) {
	now := time.Now()
	expiresAt := now.Add(ttl)
	claims := Claims{
		UserID: userID,
		Role:   role,
		MFA:    mfa,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    tokenIssuer,
			Audience:  jwt.ClaimStrings{tokenAudience},
			ID:        uuid.NewString(),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(now),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(i.secret)
	return signed, expiresAt, err
}

func (i *TokenIssuer) Verify(tokenString string) (*Claims, error) {
	claims := &Claims{}
	token, err := jwt.ParseWithClaims(tokenString, claims, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, ErrInvalidToken
		}
		return i.secret, nil
	}, jwt.WithExpirationRequired())
	if err != nil || !token.Valid {
		return nil, ErrInvalidToken
	}
	// Tokens issued before iss/aud existed have neither and stay valid until they expire (≤ JWT_TTL): a deploy
	// must not sign everyone out. A token that names a different issuer or audience is never accepted.
	if claims.Issuer != "" && claims.Issuer != tokenIssuer {
		return nil, ErrInvalidToken
	}
	if len(claims.Audience) > 0 && !slices.Contains(claims.Audience, tokenAudience) {
		return nil, ErrInvalidToken
	}
	return claims, nil
}
