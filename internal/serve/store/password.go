package store

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// The parameters of Argon2id for new hashes: the second choice of RFC 9106,
// §4. Each hash has its own beside it, so these can change.
const (
	argonTime    = 3
	argonMemory  = 64 << 10 // KiB
	argonThreads = 4
	argonKey     = 32
)

// hashing bounds the memory that sign-ins take at once.
var hashing = make(chan struct{}, 4)

// argon computes the hash of a password. It takes much memory by design, so
// only a few run at once; the others wait, as long as ctx lets them.
func argon(ctx context.Context, password string, salt []byte, time, memory uint32, threads uint8, size uint32) ([]byte, error) {
	select {
	case hashing <- struct{}{}:
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
	defer func() { <-hashing }()
	return argon2.IDKey([]byte(password), salt, time, memory, threads, size), nil
}

var b64 = base64.RawStdEncoding

// hashPassword gives the hash in the usual form: $argon2id$v=19$m=,t=,p=$salt$key.
func hashPassword(ctx context.Context, password string) (string, error) {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt) // it never fails
	key, err := argon(ctx, password, salt, argonTime, argonMemory, argonThreads, argonKey)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// checkPassword tells whether password is the one of hash.
func checkPassword(ctx context.Context, password, hash string) (bool, error) {
	var (
		version      int
		memory, time uint32
		threads      uint8
	)
	bad := errors.New("a password hash that is not one of ours")
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, bad
	}
	if _, err := fmt.Sscanf(parts[2]+" "+parts[3], "v=%d m=%d,t=%d,p=%d", &version, &memory, &time, &threads); err != nil || version != argon2.Version ||
		memory > 1<<20 || time == 0 || time > 100 || threads == 0 {
		return false, bad
	}
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return false, bad
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) < 16 || len(want) > 64 {
		return false, bad
	}
	got, err := argon(ctx, password, salt, time, memory, threads, uint32(len(want))) //nolint:gosec // at most 64
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1, err
}

// The length of a password, in characters and in bytes.
const (
	minPassword = 12
	maxPassword = 1024
)

// checkNewPassword refuses a password that is too short, longer than any
// person needs, or the same as the name.
func checkNewPassword(name, password string) error {
	switch {
	case utf8.RuneCountInString(password) < minPassword:
		return fmt.Errorf("a password has at least %d characters", minPassword)
	case len(password) > maxPassword:
		return fmt.Errorf("a password has at most %d bytes", maxPassword)
	case strings.EqualFold(name, password):
		return errors.New("a password is not the name of its user")
	}
	return nil
}
