// Vendored from aon082910/aon-signin go/signin, spec 2.0.1 (tag v2.0.1, commit 9910205).
// Do not edit here: fix it in aon-signin and copy it again together with testdata/cases.json.

package signin

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// SessionMaxAge is the longest a browser session may last (S-SESS-4).
const SessionMaxAge = 30 * 24 * time.Hour

// NewToken returns a random 32-byte token, base64url without padding (S-SESS-1, S-TOK-1).
// prefix is prepended as is, for API tokens ("hh_"); pass "" for sessions.
func NewToken(prefix string) string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("signin: no randomness: " + err.Error())
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// HashToken is what the server stores instead of the token (S-SESS-3).
func HashToken(token string) string {
	s := sha256.Sum256([]byte(token))
	return hex.EncodeToString(s[:])
}

// SessionCookie builds the session cookie (S-SESS-1, S-SESS-2). maxAge <= 0 deletes the cookie.
func SessionCookie(name, token string, secure bool, maxAge time.Duration) *http.Cookie {
	c := &http.Cookie{Name: name, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secure}
	if maxAge <= 0 {
		c.Value, c.MaxAge = "", -1
	} else {
		c.MaxAge = int(maxAge / time.Second)
	}
	return c
}

// CheckWrite applies S-CSRF-4, S-CSRF-1 and S-CSRF-2 to a cookie-authenticated request. Safe methods pass.
// allowed lists extra full origins (CORS_ORIGINS), for example "https://phone.example".
//
//   - Sec-Fetch-Site other than same-origin or none fails, unless Origin is allowed (S-CSRF-4).
//
//   - A present Origin must pass CheckOrigin (S-CSRF-1); a match is enough, so HTML forms work.
//
//   - Origin "null" passes only with Sec-Fetch-Site same-origin or none (S-CSRF-6).
//
//   - With neither header, the request must send JSON or X-AoN-Request: 1 (S-CSRF-2).
//
//   - With neither header, an app script header from scriptHeaders (S-CSRF-7) with a non-empty value
//     also passes, for example CheckWrite(r, allowed, "X-Mail-Hub"). Names a page can send without a
//     CORS preflight (Accept, Accept-Language, Content-Language, Content-Type, Range) are ignored.
//
// Every request it passes, Go's http.CrossOriginProtection also passes, except an X-Forwarded-Host
// match from a trusted proxy without Sec-Fetch-Site, and allowed origins not given to AddTrustedOrigin.
// Requests with a bearer token and no cookie skip this check (S-CSRF-3).
func (p Proxies) CheckWrite(r *http.Request, allowed []string, scriptHeaders ...string) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	origin := r.Header.Get("Origin")
	site := r.Header.Get("Sec-Fetch-Site")
	switch site {
	case "", "same-origin", "none":
	default:
		return origin != "" && originAllowed(origin, allowed)
	}
	if origin == "null" && site != "" {
		return true // S-CSRF-6: Referrer-Policy no-referrer makes same-origin forms send Origin: null
	}
	if origin != "" {
		return p.CheckOrigin(r, allowed)
	}
	if site != "" {
		return true
	}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "application/json") || r.Header.Get("X-AoN-Request") == "1" {
		return true
	}
	for _, name := range scriptHeaders {
		if !corsSafelisted(name) && strings.TrimSpace(r.Header.Get(name)) != "" {
			return true
		}
	}
	return false
}

// corsSafelisted reports whether a page may send the header without a CORS preflight (S-CSRF-7).
func corsSafelisted(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "accept", "accept-language", "content-language", "content-type", "range", "":
		return true
	}
	return false
}

func originAllowed(origin string, allowed []string) bool {
	for _, a := range allowed {
		if strings.EqualFold(strings.TrimRight(a, "/"), strings.TrimRight(origin, "/")) {
			return true
		}
	}
	return false
}

// CheckOrigin applies S-CSRF-1 only: the Origin host must match the request host,
// X-Forwarded-Host from a trusted proxy, or an allowed origin. Missing Origin passes.
// Its meaning is unchanged since 1.0.0; CheckWrite is the full check (S-CSRF-4, 1, 2).
func (p Proxies) CheckOrigin(r *http.Request, allowed []string) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	if o == "null" {
		return false
	}
	if originAllowed(o, allowed) {
		return true
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	if p.Trusted(PeerIP(r.RemoteAddr)) {
		fh := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
		return fh != "" && strings.EqualFold(u.Host, fh)
	}
	return false
}
