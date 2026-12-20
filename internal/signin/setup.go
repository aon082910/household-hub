// Vendored from aon082910/aon-signin go/signin, spec 2.0.1 (tag v2.0.1, commit 9910205).
// Do not edit here: fix it in aon-signin and copy it again together with testdata/cases.json.

package signin

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"strings"
	"sync"
)

// Crockford base32 alphabet: no I, L, O, U.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// MaxSetupTries is how many wrong codes are allowed before a new code is made (S-SETUP-5).
const MaxSetupTries = 5

// ErrSetupBusy is returned by Use while another claim with the correct code is running (S-SETUP-9).
// It is not a wrong try: do not count it in the rate limiter.
var ErrSetupBusy = errors.New("signin: another first-login claim is running")

// SetupCode holds the one-time first-login code (S-SETUP-2..9). Safe for concurrent use.
//
// The zero value (with Announce set) holds no code: call Ensure to make one. NewSetupCode makes one at once.
// No method returns the code: it only goes to Announce (S-SETUP-8).
type SetupCode struct {
	mu       sync.Mutex
	code     string // normalized, 16 chars; "" when used up or not made yet
	tries    int
	reserved bool // a Use call with the correct code is running its fn
	// Announce is called with the display form (XXXX-XXXX-XXXX-XXXX) whenever a new code is made.
	// It must write the code to the log or console only (S-SETUP-3). Tests capture the code here.
	// It is called without the lock held, so it may call Active.
	Announce func(display string)
}

// NewSetupCode makes a code and announces it.
func NewSetupCode(announce func(display string)) *SetupCode {
	s := &SetupCode{Announce: announce}
	s.Ensure()
	return s
}

// renew makes a new code. The caller holds s.mu and must pass the result to announce after unlocking.
func (s *SetupCode) renew() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("signin: no randomness: " + err.Error())
	}
	var sb strings.Builder
	for _, x := range b {
		sb.WriteByte(crockford[x&31]) // 5 bits each, 80 bits total
	}
	s.code, s.tries, s.reserved = sb.String(), 0, false
	return DisplayCode(s.code)
}

func (s *SetupCode) announce(display string) {
	if display != "" && s.Announce != nil {
		s.Announce(display)
	}
}

// Ensure makes and announces a new code if none is waiting (S-SETUP-7). Call it at start and on each
// request while the first account has no password, so a reset-password run by another process
// gets a new code in this server's log.
func (s *SetupCode) Ensure() {
	s.mu.Lock()
	shown := ""
	if s.code == "" {
		shown = s.renew()
	}
	s.mu.Unlock()
	s.announce(shown)
}

// DisplayCode formats a normalized code as XXXX-XXXX-XXXX-XXXX.
func DisplayCode(c string) string {
	if len(c) != 16 {
		return c
	}
	return c[0:4] + "-" + c[4:8] + "-" + c[8:12] + "-" + c[12:16]
}

// NormalizeCode applies S-SETUP-4: upper case, drop spaces and dashes, O->0, I/L->1.
func NormalizeCode(in string) string {
	r := strings.NewReplacer(" ", "", "-", "", "\t", "", "O", "0", "I", "1", "L", "1")
	return r.Replace(strings.ToUpper(in))
}

// match tests input under s.mu. It returns (true, "") for the right code. A wrong code counts as a
// try; the fifth makes a new code, whose display form is returned for announcing after unlock.
func (s *SetupCode) match(input string) (bool, string) {
	got := NormalizeCode(input)
	if len(got) == len(s.code) && subtle.ConstantTimeCompare([]byte(got), []byte(s.code)) == 1 {
		return true, ""
	}
	s.tries++
	if s.tries >= MaxSetupTries {
		return false, s.renew()
	}
	return false, ""
}

// Use claims the first account with the code (S-SETUP-9). For the right code it runs fn, which must
// check the new password (CheckPolicy, the repeat field), hash it and save it. The code is used up only
// if fn returns nil; if fn fails, the code stays valid, the try is not counted, and fn's error is returned.
//
// Results: (true, nil) claimed; (false, nil) wrong code or no code waiting (count it in the limiter);
// (false, ErrSetupBusy) another claim is running; (false, err) fn failed.
// fn runs without the lock held; it must not call Use or Check.
func (s *SetupCode) Use(input string, fn func() error) (bool, error) {
	s.mu.Lock()
	if s.code == "" {
		s.mu.Unlock()
		return false, nil
	}
	if s.reserved {
		s.mu.Unlock()
		return false, ErrSetupBusy
	}
	ok, shown := s.match(input)
	if !ok {
		s.mu.Unlock()
		s.announce(shown)
		return false, nil
	}
	s.reserved = true
	s.mu.Unlock()

	var err error
	func() {
		defer func() {
			if p := recover(); p != nil {
				s.mu.Lock()
				s.reserved = false
				s.mu.Unlock()
				panic(p)
			}
		}()
		if fn != nil {
			err = fn()
		}
	}()

	s.mu.Lock()
	s.reserved = false
	if err == nil {
		s.code = ""
	}
	s.mu.Unlock()
	return err == nil, err
}

// Check tests input and uses up a correct code at once. After MaxSetupTries wrong tries a new code
// is made and announced. Prefer Use, which keeps the code if saving the password fails (S-SETUP-9).
func (s *SetupCode) Check(input string) bool {
	ok, _ := s.Use(input, nil)
	return ok
}

// Active reports whether a code is waiting to be used.
func (s *SetupCode) Active() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.code != ""
}
