// Vendored from aon082910/aon-signin go/signin at commit b038548 (AoN Sign-In Spec 2.1.0).
// Do not edit here: fix aon-signin, then copy the files again.

// Package ssotest is a fake OpenID Connect provider for tests. It listens on http://127.0.0.1 (loopback
// http is allowed, S-OIDC-5), serves a discovery document, and answers the token request with an ID
// token made from the nonce of the started sign-in. Only an app's tests import it, for example
// ssotest.New(t, "app", "test-secret"). It imports nothing from the signin package, so a vendored copy
// compiles under any import path.
package ssotest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"
)

// Provider is the fake. Sub and Name are the user that "signs in" next.
type Provider struct {
	URL      string
	ClientID string
	Secret   string
	Sub      string
	Name     string // preferred_username
	// TokenStatus, when not 0 or 200, makes the token endpoint fail with it.
	TokenStatus int
	// NoIDToken leaves id_token out of the token answer.
	NoIDToken bool

	mu    sync.Mutex
	codes map[string]grant
	n     int
}

type grant struct{ nonce, challenge, redirect, sub, name string }

var b64 = base64.RawURLEncoding

// New starts a provider for clientID and secret; it stops with the test.
func New(t testing.TB, clientID, secret string) *Provider {
	p := &Provider{ClientID: clientID, Secret: secret, Sub: "user-1", Name: "someone", codes: map[string]grant{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 p.URL,
			"authorization_endpoint": p.URL + "/authorize",
			"token_endpoint":         p.URL + "/token",
		})
	})
	mux.HandleFunc("POST /token", p.tokenAnswer)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	p.URL = srv.URL
	return p
}

// Authorize plays the browser at the provider: it reads the sign-in address the app sent the browser
// to and returns the query of the callback, as if the user signed in as p.Sub.
func (p *Provider) Authorize(t testing.TB, location string) url.Values {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("client_id") != p.ClientID || q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" {
		t.Fatalf("bad authorization request: %s", location)
	}
	p.mu.Lock()
	p.n++
	code := "code-" + strconv.Itoa(p.n)
	p.codes[code] = grant{q.Get("nonce"), q.Get("code_challenge"), q.Get("redirect_uri"), p.Sub, p.Name}
	p.mu.Unlock()
	return url.Values{"code": {code}, "state": {q.Get("state")}, "iss": {p.URL}}
}

func (p *Provider) tokenAnswer(w http.ResponseWriter, r *http.Request) {
	if p.TokenStatus != 0 && p.TokenStatus != http.StatusOK {
		http.Error(w, `{"error":"invalid_grant"}`, p.TokenStatus)
		return
	}
	r.ParseForm()
	p.mu.Lock()
	g, ok := p.codes[r.PostForm.Get("code")]
	delete(p.codes, r.PostForm.Get("code"))
	p.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	switch {
	case !ok, r.PostForm.Get("grant_type") != "authorization_code", r.PostForm.Get("client_id") != p.ClientID,
		r.PostForm.Get("client_secret") != p.Secret, r.PostForm.Get("redirect_uri") != g.redirect,
		b64.EncodeToString(sum[:]) != g.challenge:
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	answer := map[string]any{"access_token": "at", "token_type": "Bearer"}
	if !p.NoIDToken {
		now := time.Now().Unix()
		answer["id_token"] = p.IDToken(map[string]any{
			"iss": p.URL, "aud": p.ClientID, "sub": g.sub, "preferred_username": g.name,
			"nonce": g.nonce, "iat": now, "exp": now + 300,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(answer)
}

// IDToken makes an unsigned-looking ID token with these claims (the app checks claims, not the signature).
func (p *Provider) IDToken(claims map[string]any) string {
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	c, _ := json.Marshal(claims)
	return b64.EncodeToString(h) + "." + b64.EncodeToString(c) + "." + b64.EncodeToString([]byte("signature"))
}
