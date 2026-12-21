// Vendored from aon082910/aon-signin go/signin at commit b038548 (AoN Sign-In Spec 2.1.0).
// Do not edit here: fix aon-signin, then copy the files again.

package signin

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Optional part (2.1): authenticator secrets at rest (S-2FA-2, S-2FA-9). An app without a second step
// calls nothing here.

const (
	// KeyFileName is the key file's name in a new app. An app that already has a key file under another
	// name keeps that name: a renamed or new key cannot open the secrets sealed with the old one.
	KeyFileName = "signin.key"
	// KeyLen is the length of the key and of the key file in bytes (AES-256).
	KeyLen = 32
)

// ErrSealed: a sealed text cannot be opened (another key, another account, or a changed value).
var ErrSealed = errors.New("signin: the sealed text cannot be opened with this key and account")

// KeyPath is where the key file is: setting (the app's own setting for another path) if it is not empty,
// else name in dataDir. name "" is KeyFileName; an app with an older key file passes that file's name.
func KeyPath(setting, dataDir, name string) string {
	if s := strings.TrimSpace(setting); s != "" {
		return s
	}
	if name == "" {
		name = KeyFileName
	}
	return filepath.Join(dataDir, name)
}

// Sealer seals short texts with AES-256-GCM. Safe for concurrent use.
type Sealer struct {
	aead    cipher.AEAD
	created bool
}

// NewSealer makes a Sealer from a 32-byte key the app already holds. Most apps use OpenSealer.
func NewSealer(key []byte) (*Sealer, error) {
	if len(key) != KeyLen {
		return nil, fmt.Errorf("signin: the key must be %d bytes, not %d", KeyLen, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead}, nil
}

// OpenSealer reads the key file, or makes it with a random key (exclusive create, mode 0600) if it does not
// exist. Call it when the server starts, never in a command such as reset-password: a command run as root
// would leave a key file the server cannot read. A file that is not 32 bytes is an error, never replaced.
func OpenSealer(path string) (*Sealer, error) {
	key, err := readKey(path)
	created := false
	if errors.Is(err, fs.ErrNotExist) {
		key, created, err = makeKey(path)
	}
	if err != nil {
		return nil, err
	}
	s, err := NewSealer(key)
	if err != nil {
		return nil, err
	}
	s.created = created
	return s, nil
}

// Created reports whether OpenSealer made a new key file. Log it ("back it up with the data"); if the app
// already has sealed secrets, the old key file is missing and they cannot be opened.
func (s *Sealer) Created() bool { return s.created }

func readKey(path string) ([]byte, error) {
	// Another process may have made the file and not written it yet: give it a moment.
	for try := 0; ; try++ {
		key, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if len(key) == KeyLen {
			return key, nil
		}
		if len(key) > KeyLen || try >= 20 {
			return nil, fmt.Errorf("signin: %s is not a %d-byte key file", path, KeyLen)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func makeKey(path string) (key []byte, created bool, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, err
	}
	key = make([]byte, KeyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) { // another process made it meanwhile
		key, err = readKey(path)
		return key, false, err
	}
	if err != nil {
		return nil, false, err
	}
	_, err = f.Write(key)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		os.Remove(path)
		return nil, false, err
	}
	return key, true, nil
}

// Seal encrypts text for one account and returns standard base64 of nonce, ciphertext and tag. account is
// the associated data: use "user:" plus the account's id, which never changes (an app that already seals
// with another value keeps it). A sealed text copied to another account does not open.
func (s *Sealer) Seal(text, account string) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return s.seal(nonce, text, account)
}

func (s *Sealer) seal(nonce []byte, text, account string) (string, error) {
	if account == "" {
		return "", errors.New("signin: Seal needs an account")
	}
	return base64.StdEncoding.EncodeToString(s.aead.Seal(bytes.Clone(nonce), nonce, []byte(text), []byte(account))), nil
}

// Open returns the text Seal was given, or ErrSealed. An empty account opens texts an app sealed before 2.1
// without associated data. Remove an app's own prefix ("gcm1:") first.
func (s *Sealer) Open(sealed, account string) (string, error) {
	if strings.ContainsAny(sealed, "\r\n") { // Go's decoder skips them, the other modules do not
		return "", ErrSealed
	}
	raw, err := base64.StdEncoding.DecodeString(sealed)
	n := s.aead.NonceSize()
	if err != nil || len(raw) < n+s.aead.Overhead() {
		return "", ErrSealed
	}
	text, err := s.aead.Open(nil, raw[:n], raw[n:], []byte(account))
	if err != nil {
		return "", ErrSealed
	}
	return string(text), nil
}
