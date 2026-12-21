package core

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"log"
	"os"
	"strings"
	"testing"
)

// oldSealed was made by the code of Household Hub 1.18.0 (before the module's Sealer): AES-256-GCM, key file
// bytes 0..31, nonce bytes 100..111, associated data "user:7", prefix gcm1:, plain text below.
const (
	oldSealed = "gcm1:ZGVmZ2hpamtsbW5vAlmNMSDaEs57Kg+j6TUyrYbm4N0oP4vgKEaH4PWPg2s="
	oldPlain  = "JBSWY3DPEHPK3PXP"
)

func storeWithKey(t *testing.T) *Store {
	t.Helper()
	s := newStore(t)
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	if err := os.WriteFile(s.KeyFile(), key, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.OpenSealer(); err != nil {
		t.Fatal(err)
	}
	return s
}

// A secret sealed by the 1.18.0 code opens through the module's Sealer, for its own account only.
func TestOpensSecretSealedByOldCode(t *testing.T) {
	s := storeWithKey(t)
	got, legacy, err := s.open(7, oldSealed)
	if err != nil || legacy || got != oldPlain {
		t.Fatalf("open: %q %v %v", got, legacy, err)
	}
	if _, _, err := s.open(8, oldSealed); !errors.Is(err, ErrNoKey) {
		t.Errorf("another account opened it: %v", err)
	}
	// a plain secret from before 1.18 is still read as it is
	if got, legacy, err := s.open(7, oldPlain); err != nil || !legacy || got != oldPlain {
		t.Errorf("plain secret: %q %v %v", got, legacy, err)
	}
}

// What the module seals is what the 1.18.0 code reads: prefix, nonce, ciphertext, "user:<id>".
func TestOldCodeOpensWhatTheModuleSeals(t *testing.T) {
	s := storeWithKey(t)
	stored, err := s.seal(7, oldPlain)
	if err != nil || !strings.HasPrefix(stored, "gcm1:") {
		t.Fatalf("seal: %q %v", stored, err)
	}
	// the 1.18.0 open, written out with the standard library
	key, _ := os.ReadFile(s.KeyFile())
	blk, _ := aes.NewCipher(key)
	g, _ := cipher.NewGCM(blk)
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, "gcm1:"))
	if err != nil || len(raw) < g.NonceSize() {
		t.Fatalf("decode: %v", err)
	}
	plain, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], []byte("user:7"))
	if err != nil || string(plain) != oldPlain {
		t.Fatalf("old open: %q %v", plain, err)
	}
	if _, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], []byte("user:8")); err == nil {
		t.Error("opened for another account")
	}
}

// The key file is made by OpenSealer when the server starts. With sealed secrets and a new key file, the log
// says they cannot be opened, and they stay unreadable (no silent plain text).
func TestOpenSealerKeyFileMissing(t *testing.T) {
	s := newStore(t)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	if _, err := s.DB.Exec(`INSERT INTO users(id,username,display_name,pass_hash,created,totp_on,totp_secret) VALUES(7,'dad','Dad','x','2026-01-01T00:00:00Z',1,?)`, oldSealed); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.open(7, oldSealed); err == nil {
		t.Fatal("opened before OpenSealer")
	}
	if err := s.OpenSealer(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "WARNING") || !strings.Contains(buf.String(), "1 sealed secret") {
		t.Errorf("no warning in the log: %q", buf.String())
	}
	if fi, err := os.Stat(s.KeyFile()); err != nil || fi.Size() != 32 {
		t.Errorf("key file %v %v", fi, err)
	}
	if _, _, err := s.open(7, oldSealed); !errors.Is(err, ErrNoKey) {
		t.Errorf("opened with a new key: %v", err)
	}
}

// A key file that is not 32 bytes is an error and is never replaced.
func TestOpenSealerBadKeyFile(t *testing.T) {
	s := newStore(t)
	os.WriteFile(s.KeyFile(), []byte("short"), 0o600)
	if err := s.OpenSealer(); err == nil {
		t.Fatal("a short key file was accepted")
	}
	if b, _ := os.ReadFile(s.KeyFile()); string(b) != "short" {
		t.Error("the key file was replaced")
	}
}

// HHUB_KEY_FILE moves the key file.
func TestKeyFileSetting(t *testing.T) {
	s := newStore(t)
	p := t.TempDir() + "/elsewhere.key"
	t.Setenv("HHUB_KEY_FILE", p)
	if s.KeyFile() != p {
		t.Fatalf("KeyFile %q", s.KeyFile())
	}
	if err := s.OpenSealer(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Error(err)
	}
}
