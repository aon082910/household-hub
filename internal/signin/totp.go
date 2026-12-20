// Vendored from aon082910/aon-signin go/signin, spec 2.0.1 (tag v2.0.1, commit 9910205).
// Do not edit here: fix it in aon-signin and copy it again together with testdata/cases.json.

package signin

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"strings"
	"time"
)

// TOTP settings (S-2FA-1): RFC 6238 with HMAC-SHA-1, 6 digits, 30-second steps, one step of drift each way.
const (
	TOTPDigits      = 6
	TOTPPeriod      = 30 // seconds
	TOTPSkew        = 1  // steps accepted before and after the current one
	TOTPSecretBytes = 20
)

// BackupCodeCount is how many backup codes one set has (S-2FA-4).
const BackupCodeCount = 10

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewTOTPSecret returns a new random secret, base32 without padding (S-2FA-1). Show it once (S-2FA-2).
func NewTOTPSecret() string {
	b := make([]byte, TOTPSecretBytes)
	if _, err := rand.Read(b); err != nil {
		panic("signin: no randomness: " + err.Error())
	}
	return b32.EncodeToString(b)
}

// decodeTOTPSecret reads base32 in any case, with or without padding and spaces.
func decodeTOTPSecret(secret string) ([]byte, bool) {
	s := strings.TrimRight(strings.ToUpper(strings.ReplaceAll(secret, " ", "")), "=")
	k, err := b32.DecodeString(s)
	if err != nil || len(k) == 0 {
		return nil, false
	}
	return k, true
}

// hotp is RFC 4226 with a choice of hash and digits (RFC 6238 appendix B uses 8 digits and SHA-256/512 too).
func hotp(key []byte, counter uint64, digits int, h func() hash.Hash) string {
	m := hmac.New(h, key)
	var c [8]byte
	binary.BigEndian.PutUint64(c[:], counter)
	m.Write(c[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	n := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	mod := uint32(1)
	for i := 0; i < digits; i++ {
		mod *= 10
	}
	s := make([]byte, digits)
	n %= mod
	for i := digits - 1; i >= 0; i-- {
		s[i] = byte('0' + n%10)
		n /= 10
	}
	return string(s)
}

// TOTPStep is the RFC 6238 time step of t.
func TOTPStep(t time.Time) int64 { return t.Unix() / TOTPPeriod }

// TOTPCode returns the 6-digit code of secret at time t ("" if the secret is not base32).
func TOTPCode(secret string, t time.Time) string {
	k, ok := decodeTOTPSecret(secret)
	if !ok {
		return ""
	}
	return hotp(k, uint64(TOTPStep(t)), TOTPDigits, sha1.New)
}

// TOTPVerify checks code against secret at time now (S-2FA-1). It accepts the current step and one
// step before or after, but only a step later than lastStep (the step of the last accepted code, 0 if
// none), so a code works once. On success it returns the code's step: save it as the new lastStep in
// the same write that accepts the code.
func TOTPVerify(secret, code string, lastStep int64, now time.Time) (step int64, ok bool) {
	code = strings.ReplaceAll(code, " ", "")
	if len(code) != TOTPDigits {
		return 0, false
	}
	for _, ch := range code {
		if ch < '0' || ch > '9' {
			return 0, false
		}
	}
	k, good := decodeTOTPSecret(secret)
	if !good {
		return 0, false
	}
	cur := TOTPStep(now)
	found := int64(-1)
	for s := cur - TOTPSkew; s <= cur+TOTPSkew; s++ {
		if s <= lastStep || s < 0 {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(hotp(k, uint64(s), TOTPDigits, sha1.New)), []byte(code)) == 1 && found < 0 {
			found = s
		}
	}
	if found < 0 {
		return 0, false
	}
	return found, true
}

// pct percent-encodes everything except RFC 3986 unreserved characters (same output in every module).
func pct(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
		}
	}
	return b.String()
}

// TOTPURI is the otpauth:// address for an authenticator app (S-2FA-2), usually shown as a QR code.
func TOTPURI(issuer, account, secret string) string {
	return "otpauth://totp/" + pct(issuer) + ":" + pct(account) + "?secret=" + pct(secret) + "&issuer=" + pct(issuer) +
		"&algorithm=SHA1&digits=6&period=30"
}

// NewBackupCodes makes a set of BackupCodeCount codes (S-2FA-4). Show codes once; store only hashes.
func NewBackupCodes() (codes, hashes []string) {
	for i := 0; i < BackupCodeCount; i++ {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			panic("signin: no randomness: " + err.Error())
		}
		var sb strings.Builder
		for _, x := range b {
			sb.WriteByte(crockford[x&31]) // 80 bits
		}
		codes = append(codes, DisplayCode(sb.String()))
		hashes = append(hashes, HashBackupCode(sb.String()))
	}
	return codes, hashes
}

// HashBackupCode is what the app stores for a backup code: SHA-256 (hex) after NormalizeCode.
func HashBackupCode(code string) string {
	s := sha256.Sum256([]byte(NormalizeCode(code)))
	return hex.EncodeToString(s[:])
}

// UseBackupCode checks input against the stored hashes (S-2FA-4). It compares with every hash in
// constant time. On success it returns the hashes without the used one; save them in the same write.
func UseBackupCode(input string, hashes []string) (rest []string, ok bool) {
	n := NormalizeCode(input)
	if len(n) != 16 {
		return hashes, false
	}
	for _, ch := range n {
		if !strings.ContainsRune(crockford, ch) {
			return hashes, false
		}
	}
	h := []byte(HashBackupCode(n))
	hit := -1
	for i, s := range hashes {
		if subtle.ConstantTimeCompare(h, []byte(s)) == 1 && hit < 0 {
			hit = i
		}
	}
	if hit < 0 {
		return hashes, false
	}
	rest = append(append([]string{}, hashes[:hit]...), hashes[hit+1:]...)
	return rest, true
}
