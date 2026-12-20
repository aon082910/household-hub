package core

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// Authenticator secrets are kept sealed with AES-256-GCM (AoN Sign-In S-2FA-2): a random 12-byte nonce per
// secret, the user id as associated data, and a random 32-byte key in its own file outside the database
// (HHUB_KEY_FILE, default totp.key next to household.db). The key file is made at first use, readable only by
// the app. Household Hub before 1.18 stored the secret as plain base32: such a secret still works, and the
// server seals it at start (SealSecrets) or the next time it is read.
//
// If the key file is lost, sealed secrets cannot be opened: the member signs in with a backup code and sets up
// the authenticator again, an admin turns two-step sign-in off for them, or `hhub reset-password` resets the
// first admin.

const sealPrefix = "gcm1:"

// ErrNoKey means a sealed secret could not be opened (the key file is missing or another one).
var ErrNoKey = errors.New("the authenticator secret cannot be opened (key file missing or changed)")

// KeyFile is where the secret key lives.
func (s *Store) KeyFile() string {
	if p := strings.TrimSpace(os.Getenv("HHUB_KEY_FILE")); p != "" {
		return p
	}
	return filepath.Join(filepath.Dir(s.Path), "totp.key")
}

// sealKey loads the key, making it on first use.
func (s *Store) sealKey() ([]byte, error) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	if s.key != nil {
		return s.key, nil
	}
	p := s.KeyFile()
	b, err := os.ReadFile(p)
	switch {
	case err == nil:
		if len(b) != 32 {
			return nil, fmt.Errorf("%s: want 32 bytes, found %d", p, len(b))
		}
	case errors.Is(err, os.ErrNotExist):
		b = make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, b); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		_, werr := f.Write(b)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			os.Remove(p)
			return nil, werr
		}
		log.Printf("made a new key file for authenticator secrets: %s (keep it with your backups of household.db)", p)
	default:
		return nil, err
	}
	s.key = b
	return b, nil
}

func (s *Store) gcm() (cipher.AEAD, error) {
	k, err := s.sealKey()
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

func aad(userID int64) []byte { return []byte(fmt.Sprintf("user:%d", userID)) }

// seal returns the stored form of an authenticator secret.
func (s *Store) seal(userID int64, secret string) (string, error) {
	g, err := s.gcm()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	return sealPrefix + base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(secret), aad(userID))), nil
}

// open returns the secret from its stored form; legacy is true for a plain secret from before 1.18.
func (s *Store) open(userID int64, stored string) (secret string, legacy bool, err error) {
	if stored == "" {
		return "", false, nil
	}
	if !strings.HasPrefix(stored, sealPrefix) {
		return stored, true, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, sealPrefix))
	if err != nil {
		return "", false, ErrNoKey
	}
	g, err := s.gcm()
	if err != nil {
		return "", false, err
	}
	if len(raw) < g.NonceSize() {
		return "", false, ErrNoKey
	}
	plain, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], aad(userID))
	if err != nil {
		return "", false, ErrNoKey
	}
	return string(plain), false, nil
}

// SealSecrets seals every authenticator secret still stored in plain text (from Household Hub before 1.18).
// The server runs it at start.
func (s *Store) SealSecrets() error {
	rows, err := s.DB.Query(`SELECT id, totp_secret FROM users WHERE totp_secret<>'' AND totp_secret NOT LIKE 'gcm1:%'`)
	if err != nil {
		return err
	}
	type plain struct {
		id  int64
		sec string
	}
	var todo []plain
	for rows.Next() {
		var p plain
		if err := rows.Scan(&p.id, &p.sec); err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, p)
	}
	rows.Close()
	for _, p := range todo {
		if err := s.resealLegacy(p.id, p.sec); err != nil {
			return err
		}
	}
	if len(todo) > 0 {
		log.Printf("sealed %d authenticator secret(s) from an older version with the key file", len(todo))
	}
	return nil
}

// resealLegacy replaces a plain secret with its sealed form, only if nobody changed it meanwhile.
func (s *Store) resealLegacy(userID int64, plain string) error {
	sealed, err := s.seal(userID, plain)
	if err != nil {
		return err
	}
	_, err = s.DB.Exec(`UPDATE users SET totp_secret=? WHERE id=? AND totp_secret=?`, sealed, userID, plain)
	return err
}
