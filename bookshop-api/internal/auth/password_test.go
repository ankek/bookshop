package auth

import (
	"errors"
	"testing"
)

func TestPasswordRoundTrip(t *testing.T) {
	// Cost 4 keeps the test fast; production uses the configured cost.
	hash, err := HashPassword("correct horse battery staple", 4)
	if err != nil {
		t.Fatal(err)
	}

	if err := VerifyPassword(hash, "correct horse battery staple"); err != nil {
		t.Fatalf("correct password rejected: %v", err)
	}
	if err := VerifyPassword(hash, "wrong"); !errors.Is(err, ErrBadCredentials) {
		t.Fatalf("want ErrBadCredentials, got %v", err)
	}
}

// The hash must be a bcrypt hash, so credentials stored by the Java app's
// BCryptPasswordEncoder verify unchanged and no user is forced to reset.
func TestVerifiesJavaBCryptHash(t *testing.T) {
	// bcrypt hash of "password" at cost 10 in the $2a$ format Spring Security
	// produces, generated OUTSIDE Go (python bcrypt) so this is a real
	// cross-implementation check rather than a round-trip through our own code.
	const javaHash = "$2a$10$TNbDlXOoyeF8HPf.iFYK6ebfIRvbIq2Buc8jhJgmbGUkBL/.66fh6"

	if err := VerifyPassword(javaHash, "password"); err != nil {
		t.Fatalf("a hash written by the Java app must still verify: %v", err)
	}
	if err := VerifyPassword(javaHash, "Password"); !errors.Is(err, ErrBadCredentials) {
		t.Fatal("password comparison must stay case-sensitive")
	}
}
