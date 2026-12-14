package auth

import (
	"errors"
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

// ErrBadCredentials is returned for both an unknown user and a wrong password,
// so the caller cannot distinguish them and enumerate accounts.
var ErrBadCredentials = errors.New("invalid username or password")

// HashPassword hashes a password with bcrypt.
//
// The algorithm and cost are preserved from the Java app's
// BCryptPasswordEncoder so stored credentials verify unchanged and no user is
// forced to reset (input.md §4, SECURITY).
func HashPassword(password string, cost int) (string, error) {
	if cost <= 0 {
		cost = bcrypt.DefaultCost
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), cost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	return string(hash), nil
}

// VerifyPassword checks a password against a stored hash.
func VerifyPassword(hash, password string) error {
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		return ErrBadCredentials
	}
	return nil
}
