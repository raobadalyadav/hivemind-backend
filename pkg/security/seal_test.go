package security

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestSealer_RoundTripAndBinding(t *testing.T) {
	s := NewSealer("a-secret-of-at-least-32-characters!!")
	a, _ := s.Seal("1234567890", "user-1")
	b, _ := s.Seal("1234567890", "user-1")
	if a == b {
		t.Fatal("each seal must use a fresh nonce")
	}
	if got, err := s.Open(a, "user-1"); err != nil || got != "1234567890" {
		t.Fatalf("open: %q %v", got, err)
	}
	if _, err := s.Open(a, "user-2"); err == nil {
		t.Fatal("a value sealed for one owner must not open for another")
	}
	if _, err := NewSealer("another-secret-of-at-least-32-chars").Open(a, "user-1"); err == nil {
		t.Fatal("the wrong key must not open it")
	}
	if _, err := s.Open("not base64 !!", ""); err == nil {
		t.Fatal("garbage must not open")
	}
}

// RFC 6238 appendix B (SHA-1, secret "12345678901234567890"), 6-digit truncation of the published 8-digit codes.
func TestTOTP_RFC6238Vectors(t *testing.T) {
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	for ts, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924"} {
		step, ok := VerifyTOTP(secret, want, time.Unix(ts, 0))
		if !ok || step != ts/30 {
			t.Errorf("t=%d: code %s should verify at step %d, got %d %v", ts, want, ts/30, step, ok)
		}
	}
	if _, ok := VerifyTOTP(secret, "000000", time.Unix(59, 0)); ok {
		t.Error("a wrong code must fail")
	}
	// one step of clock drift is tolerated, three are not
	if _, ok := VerifyTOTP(secret, "287082", time.Unix(59+30, 0)); !ok {
		t.Error("one step late should pass")
	}
	if _, ok := VerifyTOTP(secret, "287082", time.Unix(59+90, 0)); ok {
		t.Error("three steps late must fail")
	}
}

func TestVerify_LegacyTokensWithoutIssuerStillWork_ForeignOnesDoNot(t *testing.T) {
	iss := NewTokenIssuer("a-secret-of-at-least-32-characters!!", time.Hour)
	sign := func(c Claims) string {
		s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(iss.secret)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	exp := jwt.NewNumericDate(time.Now().Add(time.Hour))
	if _, err := iss.Verify(sign(Claims{UserID: "u", Role: "user", RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: exp}})); err != nil {
		t.Fatalf("a token issued before iss/aud existed must keep working until it expires: %v", err)
	}
	if _, err := iss.Verify(sign(Claims{UserID: "u", RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: exp, Issuer: "someone-else"}})); err == nil {
		t.Fatal("a foreign issuer must be refused")
	}
	if _, err := iss.Verify(sign(Claims{UserID: "u", RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: exp, Audience: jwt.ClaimStrings{"another-service"}}})); err == nil {
		t.Fatal("a token for another audience must be refused")
	}
	if _, err := iss.Verify(sign(Claims{UserID: "u"})); err == nil {
		t.Fatal("a token without an expiry must be refused")
	}
}
