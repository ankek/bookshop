package auth

import (
	"errors"
	"testing"
	"time"
)

func testSigner() *Signer { return &Signer{secret: []byte("test-secret-not-for-production-use")} }

// A cover token travels in a URL and therefore lands in proxy and browser
// logs. It must not be usable as a session token.
func TestAudienceSeparation(t *testing.T) {
	s := testSigner()

	cover, err := s.Issue(7, AudienceCover, "42", time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.Verify(cover, AudienceAccess); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("a cover token must not verify as an access token, got %v", err)
	}
	if _, err := s.Verify(cover, AudienceCover); err != nil {
		t.Fatalf("a cover token must verify as itself: %v", err)
	}
}

// Scoped tokens are bound to the specific resource being fetched
// (input.md §4, HTTP LAYER).
func TestScopedTokenIsBoundToResource(t *testing.T) {
	s := testSigner()

	token, err := s.Issue(7, AudienceCover, "42", time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.VerifyResource(token, AudienceCover, "42"); err != nil {
		t.Fatalf("token must verify for its own resource: %v", err)
	}
	if _, err := s.VerifyResource(token, AudienceCover, "43"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("a token for book 42 must not fetch book 43, got %v", err)
	}
}

func TestExpiredTokenIsDistinguishable(t *testing.T) {
	s := testSigner()

	token, err := s.Issue(7, AudienceAccess, "", -time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	// The client needs to tell "refresh me" from "re-authenticate".
	if _, err := s.Verify(token, AudienceAccess); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("want ErrTokenExpired, got %v", err)
	}
}

// A token signed with a different secret must not verify: this is the check
// that makes per-installation secret generation meaningful.
func TestForeignSecretRejected(t *testing.T) {
	issuer := testSigner()
	other := &Signer{secret: []byte("a-completely-different-secret-value")}

	token, err := issuer.Issue(7, AudienceAccess, "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Verify(token, AudienceAccess); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("want ErrTokenInvalid, got %v", err)
	}
}

// alg=none is the classic JWT bypass; ParseWithClaims must refuse it.
func TestNoneAlgorithmRejected(t *testing.T) {
	s := testSigner()
	// {"alg":"none","typ":"JWT"}.{"uid":1,"aud_kind":"access"}.
	forged := "eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0." +
		"eyJ1aWQiOjEsImF1ZF9raW5kIjoiYWNjZXNzIn0."
	if _, err := s.Verify(forged, AudienceAccess); err == nil {
		t.Fatal("alg=none must be rejected")
	}
}

func TestRefreshTokenHashIsStable(t *testing.T) {
	a := HashRefreshToken("token-value")
	b := HashRefreshToken("token-value")
	c := HashRefreshToken("other-value")

	if string(a) != string(b) {
		t.Fatal("hashing must be deterministic")
	}
	if string(a) == string(c) {
		t.Fatal("different tokens must hash differently")
	}
	if string(a) == "token-value" {
		t.Fatal("the raw token must never be the stored value")
	}
}
