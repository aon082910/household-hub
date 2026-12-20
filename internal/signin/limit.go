// Vendored from aon082910/aon-signin go/signin, spec 2.0.1 (tag v2.0.1, commit 9910205).
// Do not edit here: fix it in aon-signin and copy it again together with testdata/cases.json.

package signin

import (
	"strings"
	"sync"
	"time"
)

// Limiter counts failed sign-in tries per key (S-RATE-1, S-RATE-2). Safe for concurrent use.
type Limiter struct {
	Max    int           // failures allowed in Window (default 10)
	Window time.Duration // default 15 minutes
	Now    func() time.Time

	mu   sync.Mutex
	hits map[string]*hit
}

type hit struct {
	n     int
	first time.Time
}

// LimitKey builds the key from the client address and the username (case-insensitive).
func LimitKey(client, username string) string { return client + "|" + strings.ToLower(username) }

func (l *Limiter) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

func (l *Limiter) cfg() (int, time.Duration) {
	m, w := l.Max, l.Window
	if m <= 0 {
		m = 10
	}
	if w <= 0 {
		w = 15 * time.Minute
	}
	return m, w
}

// Blocked reports whether key has used up its tries in the current window.
func (l *Limiter) Blocked(key string) bool {
	m, w := l.cfg()
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.hits[key]
	if h == nil {
		return false
	}
	if l.now().Sub(h.first) > w {
		delete(l.hits, key)
		return false
	}
	return h.n >= m
}

// Fail records one failed try.
func (l *Limiter) Fail(key string) {
	_, w := l.cfg()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hits == nil {
		l.hits = map[string]*hit{}
	}
	now := l.now()
	if h := l.hits[key]; h != nil && now.Sub(h.first) <= w {
		h.n++
	} else {
		l.hits[key] = &hit{n: 1, first: now}
	}
	if len(l.hits) > 10000 {
		for k, h := range l.hits {
			if now.Sub(h.first) > w {
				delete(l.hits, k)
			}
		}
	}
}

// Success clears the counter for key.
func (l *Limiter) Success(key string) {
	l.mu.Lock()
	delete(l.hits, key)
	l.mu.Unlock()
}
