// Package auth owns users, passwords, sessions, two-factor authentication,
// login throttling, and the audit log.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// MinPasswordLength is the shortest allowed password. There are no character
// class rules; long passphrases are welcome.
const MinPasswordLength = 12

// Password policy errors.
var (
	ErrPasswordTooShort = errors.New("auth: password is shorter than 12 characters")
	ErrPasswordCommon   = errors.New("auth: password is in the common password list")
)

// The embedded list is the 10k-most-common list from SecLists (MIT, see
// data/LICENSE-SecLists.txt).
//
//go:embed data/common-passwords.txt
var commonPasswordsRaw string

var commonPasswords = sync.OnceValue(func() map[string]struct{} {
	out := map[string]struct{}{}
	for _, line := range strings.Split(commonPasswordsRaw, "\n") {
		p := strings.TrimSpace(line)
		if p != "" {
			out[strings.ToLower(p)] = struct{}{}
		}
	}
	return out
})

// ValidatePassword enforces the password policy.
func ValidatePassword(password string) error {
	if utf8.RuneCountInString(password) < MinPasswordLength {
		return ErrPasswordTooShort
	}
	if _, ok := commonPasswords()[strings.ToLower(password)]; ok {
		return ErrPasswordCommon
	}
	return nil
}

type argon2Params struct {
	memory      uint32
	iterations  uint32
	parallelism uint8
	saltLength  uint32
	keyLength   uint32
}

// OWASP's minimal recommended Argon2id parameters (19 MiB, t=2, p=1).
var defaultArgon2 = argon2Params{
	memory:      19 * 1024,
	iterations:  2,
	parallelism: 1,
	saltLength:  16,
	keyLength:   32,
}

// HashPassword returns a PHC-formatted Argon2id hash.
func HashPassword(password string) (string, error) {
	return hashPassword(password, defaultArgon2)
}

func hashPassword(password string, p argon2Params) (string, error) {
	salt := make([]byte, p.saltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: generate salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, p.iterations, p.memory, p.parallelism, p.keyLength)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, p.memory, p.iterations, p.parallelism,
		enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// VerifyPassword checks password against a PHC-formatted Argon2id hash in
// constant time relative to the derived key comparison.
func VerifyPassword(encoded, password string) (bool, error) {
	p, salt, want, err := parseHash(encoded)
	if err != nil {
		return false, err
	}
	got := argon2.IDKey([]byte(password), salt, p.iterations, p.memory, p.parallelism, uint32(len(want))) //nolint:gosec // a parsed argon2 key length fits in uint32
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

func parseHash(encoded string) (argon2Params, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return argon2Params{}, nil, nil, errors.New("auth: unsupported password hash format")
	}
	if !strings.HasPrefix(parts[2], "v=") {
		return argon2Params{}, nil, nil, errors.New("auth: missing argon2 version")
	}
	version, err := strconv.Atoi(strings.TrimPrefix(parts[2], "v="))
	if err != nil || version != argon2.Version {
		return argon2Params{}, nil, nil, errors.New("auth: unsupported argon2 version")
	}
	var p argon2Params
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.memory, &p.iterations, &p.parallelism); err != nil {
		return argon2Params{}, nil, nil, fmt.Errorf("auth: parse argon2 parameters: %w", err)
	}
	enc := base64.RawStdEncoding
	salt, err := enc.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return argon2Params{}, nil, nil, errors.New("auth: invalid argon2 salt")
	}
	key, err := enc.DecodeString(parts[5])
	if err != nil || len(key) == 0 {
		return argon2Params{}, nil, nil, errors.New("auth: invalid argon2 key")
	}
	return p, salt, key, nil
}
