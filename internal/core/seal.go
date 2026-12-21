package core

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"hhub/internal/signin"
)

// Authenticator secrets are kept sealed with AES-256-GCM (AoN Sign-In S-2FA-2, S-2FA-9) by the sign-in module's
// Sealer: a random 12-byte nonce per secret, "user:<id>" as associated data, and a random 32-byte key in its own
// file outside the database (HHUB_KEY_FILE, default totp.key next to household.db). The stored text is the
// prefix gcm1: and the module's sealed text, the same as Household Hub 1.18 wrote, so older secrets still open.
// Household Hub before 1.18 stored the secret as plain base32: such a secret still works, and the server seals
// it at start (SealSecrets) or the next time it is read.
//
// The key file is opened (or made) when the server starts (OpenSealer), never by a command such as
// reset-password. If the key file is lost, sealed secrets cannot be opened: the member signs in with a backup
// code and sets up the authenticator again, an admin turns two-step sign-in off for them, or
// `hhub reset-password` resets the first admin.

const sealPrefix = "gcm1:"

// ErrNoKey means a sealed secret could not be opened (the key file is missing or another one).
var ErrNoKey = errors.New("the authenticator secret cannot be opened (key file missing or changed)")

// KeyFile is where the secret key lives.
func (s *Store) KeyFile() string {
	return signin.KeyPath(os.Getenv("HHUB_KEY_FILE"), filepath.Dir(s.Path), "totp.key")
}

// OpenSealer opens the key file, making it if it is not there. The server calls it once at start. When the
// file is new but secrets sealed earlier exist, the old key file is missing: they cannot be opened.
func (s *Store) OpenSealer() error {
	sl, err := signin.OpenSealer(s.KeyFile())
	if err != nil {
		return err
	}
	if sl.Created() {
		var n int
		s.DB.QueryRow(`SELECT COUNT(*) FROM users WHERE totp_secret LIKE 'gcm1:%'`).Scan(&n)
		if n > 0 {
			log.Printf("WARNING: the key file for authenticator secrets was missing and a new one was made (%s): %d sealed secret(s) cannot be opened; those members sign in with a backup code and set up the authenticator again", s.KeyFile(), n)
		} else {
			log.Printf("made a new key file for authenticator secrets: %s (keep it with your backups of household.db)", s.KeyFile())
		}
	}
	s.keyMu.Lock()
	s.sealer = sl
	s.keyMu.Unlock()
	return nil
}

func (s *Store) sealerOrErr() (*signin.Sealer, error) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	if s.sealer == nil {
		return nil, errors.New("the key file for authenticator secrets is not open")
	}
	return s.sealer, nil
}

func aad(userID int64) string { return fmt.Sprintf("user:%d", userID) }

// seal returns the stored form of an authenticator secret.
func (s *Store) seal(userID int64, secret string) (string, error) {
	sl, err := s.sealerOrErr()
	if err != nil {
		return "", err
	}
	t, err := sl.Seal(secret, aad(userID))
	if err != nil {
		return "", err
	}
	return sealPrefix + t, nil
}

// open returns the secret from its stored form; legacy is true for a plain secret from before 1.18.
func (s *Store) open(userID int64, stored string) (secret string, legacy bool, err error) {
	if stored == "" {
		return "", false, nil
	}
	if !strings.HasPrefix(stored, sealPrefix) {
		return stored, true, nil
	}
	sl, err := s.sealerOrErr()
	if err != nil {
		return "", false, err
	}
	plain, err := sl.Open(strings.TrimPrefix(stored, sealPrefix), aad(userID))
	if err != nil {
		return "", false, ErrNoKey
	}
	return plain, false, nil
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
