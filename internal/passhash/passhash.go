// Package passhash hashes and checks passwords: PBKDF2-SHA256 from
// the standard library, encoded as pbkdf2-sha256$<iter>$<salt>$<key>.
package passhash

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	Scheme     = "pbkdf2-sha256"
	Iterations = 600_000 // OWASP 2023 guidance for PBKDF2-HMAC-SHA256
	MinLength  = 12
	saltBytes  = 16
	keyBytes   = 32
)

// common is a short list of passwords that pass the length rule but
// are still guessed first.
var common = map[string]bool{
	"passwordpassword": true, "password1234": true, "123456789012": true, "qwertyuiopas": true,
	"iloveyou1234": true, "letmeinletmein": true, "administrator": true, "changemechangeme": true,
	"welcome12345": true, "password123!": true, "qwerty123456": true, "1234567890ab": true,
	"aaaaaaaaaaaa": true, "abcdefghijkl": true, "000000000000": true, "111111111111": true,
}

// Check returns why a new password is unacceptable, or nil.
func Check(password string) error {
	if len([]rune(password)) < MinLength {
		return fmt.Errorf("password must be at least %d characters", MinLength)
	}
	if len(password) > 1024 {
		return errors.New("password is too long")
	}
	if common[strings.ToLower(password)] {
		return errors.New("that password is too common; pick another")
	}
	return nil
}

// Hash returns the encoded hash of password (after Check).
func Hash(password string) (string, error) {
	if err := Check(password); err != nil {
		return "", err
	}
	salt := make([]byte, saltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, Iterations, keyBytes)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s", Scheme, Iterations, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// Validate checks that an encoded hash is well formed.
func Validate(encoded string) error {
	_, _, _, err := parse(encoded)
	return err
}

func parse(encoded string) (iter int, salt, key []byte, err error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != Scheme {
		return 0, nil, nil, fmt.Errorf("password hash must look like %s$<iter>$<salt>$<key> (make one with: memport-web hash-password)", Scheme)
	}
	iter, err = strconv.Atoi(parts[1])
	if err != nil || iter < 100_000 {
		return 0, nil, nil, errors.New("password hash: bad or too-low iteration count")
	}
	enc := base64.RawStdEncoding
	if salt, err = enc.DecodeString(parts[2]); err != nil {
		return 0, nil, nil, errors.New("password hash: bad salt encoding")
	}
	if key, err = enc.DecodeString(parts[3]); err != nil || len(key) == 0 {
		return 0, nil, nil, errors.New("password hash: bad key encoding")
	}
	return iter, salt, key, nil
}

// Verify reports whether password matches encoded. A malformed or
// empty hash never matches.
func Verify(encoded, password string) bool {
	iter, salt, want, err := parse(encoded)
	if err != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// dummy is verified against when an account doesn't exist, so a
// login for an unknown email costs the same time as a real one.
var dummy = func() string {
	h, _ := Hash("dummy-password-for-timing")
	return h
}()

// VerifyOrDummy is Verify that spends the same time when encoded is
// empty (no such user) and then reports false.
func VerifyOrDummy(encoded, password string) bool {
	if encoded == "" {
		Verify(dummy, password)
		return false
	}
	return Verify(encoded, password)
}
