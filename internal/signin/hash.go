// Vendored from aon082910/aon-signin go/signin, spec 2.0.1 (tag v2.0.1, commit 9910205).
// Do not edit here: fix it in aon-signin and copy it again together with testdata/cases.json.

// Package signin is the Go reference module for the AoN Sign-In Spec (SPEC.md in the repo root).
// Rule IDs such as S-PASS-1 point at the spec.
package signin

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/scrypt"
)

// Argon2id settings for new hashes (S-PASS-1): OWASP minimum, fits a Raspberry Pi.
const (
	ArgonMemory  = 19456 // KiB
	ArgonTime    = 2
	ArgonThreads = 1
	argonSaltLen = 16
	argonKeyLen  = 32
)

// Password limits (S-PASS-4).
const (
	MinPasswordLen = 12
	MaxPasswordLen = 256 // bytes
)

var (
	ErrPasswordShort = fmt.Errorf("use at least %d characters", MinPasswordLen)
	ErrPasswordLong  = fmt.Errorf("use at most %d bytes", MaxPasswordLen)
	errFormat        = errors.New("unknown or broken hash format")
)

// CheckPolicy reports whether pw may be used as a new password (S-PASS-4).
func CheckPolicy(pw string) error {
	if len([]rune(pw)) < MinPasswordLen {
		return ErrPasswordShort
	}
	if len(pw) > MaxPasswordLen {
		return ErrPasswordLong
	}
	return nil
}

// Hash returns an argon2id PHC string for pw (S-PASS-1).
func Hash(pw string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(pw), salt, ArgonTime, ArgonMemory, ArgonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", ArgonMemory, ArgonTime, ArgonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

var b64 = base64.RawStdEncoding

// decodeB64 reads standard or passlib "adapted" base64 ('.' for '+'), with or without padding.
func decodeB64(s string) ([]byte, error) {
	s = strings.TrimRight(strings.ReplaceAll(s, ".", "+"), "=")
	return b64.DecodeString(s)
}

var dummyHash, _ = Hash("aon-signin dummy password")

// VerifyDummy spends the same time as a real argon2id check. Call it when the user does not exist (S-PASS-5).
func VerifyDummy(pw string) { Verify(pw, dummyHash) }

// Verify checks pw against a stored hash in any supported format (S-PASS-2).
// needsRehash is true when the hash should be replaced with Hash(pw) after a successful sign-in (S-PASS-3).
func Verify(pw, stored string) (ok, needsRehash bool) {
	if len(pw) > MaxPasswordLen*4 {
		return false, false
	}
	switch {
	case strings.HasPrefix(stored, "$argon2id$"):
		return verifyArgon(pw, stored)
	case strings.HasPrefix(stored, "$2a$"), strings.HasPrefix(stored, "$2b$"), strings.HasPrefix(stored, "$2y$"):
		return bcrypt.CompareHashAndPassword([]byte(stored), []byte(pw)) == nil, true
	case strings.HasPrefix(stored, "$scrypt$"):
		ok, _ := verifyScrypt(pw, stored)
		return ok, true
	case strings.HasPrefix(stored, "$pbkdf2-sha256$"), strings.HasPrefix(stored, "$pbkdf2-sha512$"):
		ok, _ := verifyPBKDF2(pw, stored)
		return ok, true
	}
	return false, false
}

// ArgonCost is an argon2id cost: memory in KiB, time (passes) and threads.
type ArgonCost struct{ Memory, Time, Threads uint32 }

// VerifyBounded is Verify for stored hashes that code the app does not trust may have written (S-PASS-6,
// S-PASS-7). It accepts only argon2id, and refuses a hash whose memory, time or threads is above max, or
// whose salt or key is longer than 64 bytes, before spending any cost. A refused hash gives (false, false).
func VerifyBounded(pw, stored string, max ArgonCost) (ok, needsRehash bool) {
	if len(pw) > MaxPasswordLen*4 || !strings.HasPrefix(stored, "$argon2id$") {
		return false, false
	}
	parts := strings.Split(stored, "$")
	if len(parts) != 6 {
		return false, false
	}
	var m, t, p uint64
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil ||
		m > uint64(max.Memory) || t > uint64(max.Time) || p > uint64(max.Threads) {
		return false, false
	}
	salt, err1 := decodeB64(parts[4])
	want, err2 := decodeB64(parts[5])
	if err1 != nil || err2 != nil || len(salt) > 64 || len(want) > 64 {
		return false, false
	}
	return verifyArgon(pw, stored)
}

func verifyArgon(pw, stored string) (bool, bool) {
	// $argon2id$v=19$m=..,t=..,p=..$salt$key
	parts := strings.Split(stored, "$")
	if len(parts) != 6 || parts[2] != "v=19" {
		return false, false
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil || m == 0 || t == 0 || p == 0 {
		return false, false
	}
	salt, err1 := decodeB64(parts[4])
	want, err2 := decodeB64(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false, false
	}
	got := argon2.IDKey([]byte(pw), salt, t, m, p, uint32(len(want)))
	ok := subtle.ConstantTimeCompare(got, want) == 1
	weak := m < ArgonMemory || t < ArgonTime || p < ArgonThreads || len(want) < argonKeyLen
	return ok, ok && weak
}

func verifyScrypt(pw, stored string) (bool, error) {
	// $scrypt$ln=16,r=8,p=1$salt$key
	parts := strings.Split(stored, "$")
	if len(parts) != 5 {
		return false, errFormat
	}
	var ln, r, p int
	if _, err := fmt.Sscanf(parts[2], "ln=%d,r=%d,p=%d", &ln, &r, &p); err != nil || ln < 1 || ln > 30 {
		return false, errFormat
	}
	salt, err1 := decodeB64(parts[3])
	want, err2 := decodeB64(parts[4])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false, errFormat
	}
	got, err := scrypt.Key([]byte(pw), salt, 1<<ln, r, p, len(want))
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

func verifyPBKDF2(pw, stored string) (bool, error) {
	// $pbkdf2-sha512$310000$salt$key (passlib adapted base64)
	parts := strings.Split(stored, "$")
	if len(parts) != 5 {
		return false, errFormat
	}
	var h func() hash.Hash
	switch parts[1] {
	case "pbkdf2-sha256":
		h = sha256.New
	case "pbkdf2-sha512":
		h = sha512.New
	default:
		return false, errFormat
	}
	iter, err := strconv.Atoi(parts[2])
	if err != nil || iter < 1 || iter > 10_000_000 {
		return false, errFormat
	}
	salt, err1 := decodeB64(parts[3])
	want, err2 := decodeB64(parts[4])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false, errFormat
	}
	got, err := pbkdf2.Key(h, pw, salt, iter, len(want))
	if err != nil {
		return false, err
	}
	return hmac.Equal(got, want), nil
}
