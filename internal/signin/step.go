// Vendored from aon082910/aon-signin go/signin, spec 2.0.1 (tag v2.0.1, commit 9910205).
// Do not edit here: fix it in aon-signin and copy it again together with testdata/cases.json.

package signin

import (
	"errors"
	"sync"
	"time"
)

// Second-step settings (S-2FA-5).
const (
	SecondStepTTL      = 5 * time.Minute
	MaxSecondStepTries = 5
)

var (
	// ErrStepEnded: the pending second step is unknown, used, expired or ended after too many wrong
	// codes. The user must enter the password again.
	ErrStepEnded = errors.New("signin: the second step ended; sign in again")
	// ErrStepBusy: another check with the same token is running. Not a wrong try.
	ErrStepBusy = errors.New("signin: the second step is being checked")
	// ErrPendingFull: too many pending sign-ins; try again later.
	ErrPendingFull = errors.New("signin: too many sign-ins are waiting")
)

// SecondStep keeps the pending second steps between a correct password and a right code (S-2FA-5).
// Safe for concurrent use. The zero value uses SecondStepTTL, MaxSecondStepTries and 10000 entries.
// For S-2FA-6 (enrolment required) use a second SecondStep, so its tokens cannot pass the code step.
type SecondStep struct {
	TTL      time.Duration
	MaxTries int
	Max      int
	Now      func() time.Time

	mu sync.Mutex
	m  map[string]*stepEntry // key: HashToken(token)
}

type stepEntry struct {
	user    string
	expires time.Time
	tries   int
	busy    bool
}

func (s *SecondStep) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *SecondStep) cfg() (time.Duration, int, int) {
	ttl, tries, max := s.TTL, s.MaxTries, s.Max
	if ttl <= 0 {
		ttl = SecondStepTTL
	}
	if tries <= 0 {
		tries = MaxSecondStepTries
	}
	if max <= 0 {
		max = 10000
	}
	return ttl, tries, max
}

// purge drops expired entries. The caller holds s.mu.
func (s *SecondStep) purge(now time.Time) {
	for k, e := range s.m {
		if !now.Before(e.expires) && !e.busy {
			delete(s.m, k)
		}
	}
}

// Begin starts a pending second step for user and returns its token. Send the token in an HttpOnly
// cookie (SessionCookie with SecondStepTTL) or a hidden form field, never in the address.
func (s *SecondStep) Begin(user string) (string, error) {
	ttl, _, max := s.cfg()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]*stepEntry{}
	}
	now := s.now()
	if len(s.m) >= max {
		s.purge(now)
		if len(s.m) >= max {
			return "", ErrPendingFull
		}
	}
	tok := NewToken("")
	s.m[HashToken(tok)] = &stepEntry{user: user, expires: now.Add(ttl)}
	return tok, nil
}

// live returns the entry for token if it exists and has not expired. The caller holds s.mu.
func (s *SecondStep) live(token string) (string, *stepEntry) {
	k := HashToken(token)
	e := s.m[k]
	if e == nil {
		return k, nil
	}
	if !s.now().Before(e.expires) {
		delete(s.m, k)
		return k, nil
	}
	return k, e
}

// Peek returns the user of a live pending step without using it (for an enrolment page).
func (s *SecondStep) Peek(token string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, e := s.live(token)
	if e == nil {
		return "", false
	}
	return e.user, true
}

// Check runs check(user) for the pending step of token. check verifies the code (TOTPVerify or
// UseBackupCode) and saves the new last step or the remaining backup codes.
//
// Results: (user, true, nil) right code, the step is used up: make the session;
// (user, false, nil) wrong code: count it in the limiter (after MaxTries wrong codes the step ends);
// ("", false, ErrStepEnded) unknown, used or expired: ask for the password again;
// (user, false, ErrStepBusy) another check is running: not a wrong try;
// (user, false, err) check failed with err: not a wrong try, the step stays.
// check runs without the lock held; it must not call Check with the same token.
func (s *SecondStep) Check(token string, check func(user string) (bool, error)) (string, bool, error) {
	_, maxTries, _ := s.cfg()
	s.mu.Lock()
	k, e := s.live(token)
	if e == nil {
		s.mu.Unlock()
		return "", false, ErrStepEnded
	}
	if e.busy {
		s.mu.Unlock()
		return e.user, false, ErrStepBusy
	}
	e.busy = true
	user := e.user
	s.mu.Unlock()

	ok, err := false, error(nil)
	func() {
		defer func() {
			if p := recover(); p != nil {
				s.mu.Lock()
				e.busy = false
				s.mu.Unlock()
				panic(p)
			}
		}()
		ok, err = check(user)
	}()

	s.mu.Lock()
	defer s.mu.Unlock()
	e.busy = false
	switch {
	case err != nil:
		return user, false, err
	case ok:
		delete(s.m, k)
		return user, true, nil
	}
	e.tries++
	if e.tries >= maxTries {
		delete(s.m, k)
	}
	return user, false, nil
}

// End removes a pending step (for example on "cancel").
func (s *SecondStep) End(token string) {
	s.mu.Lock()
	delete(s.m, HashToken(token))
	s.mu.Unlock()
}
