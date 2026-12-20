package sso_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"hhub/internal/signin"
	"hhub/internal/sso"
	"hhub/internal/sso/ssotest"
)

func client(t *testing.T, p *ssotest.Provider) *sso.Client {
	t.Helper()
	c, err := sso.New(sso.Config{Issuer: p.URL, ClientID: p.ClientID, ClientSecret: p.Secret, RedirectURL: "http://app.test/auth/oidc/callback"})
	if err != nil || c == nil {
		t.Fatalf("New: %v %v", c, err)
	}
	if err := c.Discover(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c
}

// run does start, provider and callback, and returns what Finish gives.
func run(t *testing.T, c *sso.Client, p *ssotest.Provider, account string, tamper func(q url.Values, ck *http.Cookie)) (signin.IDClaims, string, error) {
	t.Helper()
	rec := httptest.NewRecorder()
	loc, err := c.Begin(rec, account, false)
	if err != nil {
		t.Fatal(err)
	}
	ck := rec.Result().Cookies()[0]
	if ck.Name != sso.BindingCookie || !ck.HttpOnly || ck.MaxAge != 600 {
		t.Fatalf("binding cookie: %+v", ck)
	}
	q := p.Authorize(t, loc)
	if tamper != nil {
		tamper(q, ck)
	}
	r := httptest.NewRequest("GET", "/auth/oidc/callback?"+q.Encode(), nil)
	r.AddCookie(ck)
	rec = httptest.NewRecorder()
	claims, link, err := c.Finish(context.Background(), rec, r, false)
	if got := rec.Result().Cookies(); len(got) != 1 || got[0].Name != sso.BindingCookie || got[0].MaxAge >= 0 {
		t.Fatalf("binding cookie not deleted: %+v", got)
	}
	return claims, link, err
}

func TestOffUntilConfigured(t *testing.T) {
	for _, cfg := range []sso.Config{{}, {Issuer: "https://idp.test", ClientID: "x"}, {ClientID: "x", RedirectURL: "https://a/cb"}} {
		if c, err := sso.New(cfg); c != nil || err != nil {
			t.Fatalf("%+v: want off, got %v %v", cfg, c, err)
		}
	}
	if _, err := sso.New(sso.Config{Issuer: "http://idp.example", ClientID: "x", RedirectURL: "https://a/cb"}); err == nil {
		t.Fatal("plain http issuer on another host must be refused (S-OIDC-5)")
	}
	cfg := sso.FromEnv(func(k string) string {
		return map[string]string{"OIDC_ISSUER": " https://idp.test ", "OIDC_CLIENT_ID": "app", "OIDC_REDIRECT_URL": "https://a/cb", "OIDC_PROVIDER_2FA": "on"}[k]
	})
	if !cfg.On() || cfg.Issuer != "https://idp.test" || !cfg.ProviderTwoFactor || cfg.ClientSecret != "" {
		t.Fatalf("FromEnv: %+v", cfg)
	}
	if sso.FromEnv(func(string) string { return "" }).ProviderTwoFactor {
		t.Fatal("OIDC_PROVIDER_2FA must default off")
	}
}

func TestSignIn(t *testing.T) {
	p := ssotest.New(t, "app", "s3cret")
	c := client(t, p)
	claims, link, err := run(t, c, p, "", nil)
	if err != nil || link != "" || claims.Key() != p.URL+"|user-1" {
		t.Fatalf("got %+v %q %v", claims, link, err)
	}
	claims, link, err = run(t, c, p, "aon0829", nil)
	if err != nil || link != "aon0829" {
		t.Fatalf("link: %+v %q %v", claims, link, err)
	}
}

func TestRefusals(t *testing.T) {
	p := ssotest.New(t, "app", "s3cret")
	c := client(t, p)
	cases := map[string]func(q url.Values, ck *http.Cookie){
		"binding": func(q url.Values, ck *http.Cookie) { ck.Value = "other" },
		"state":   func(q url.Values, ck *http.Cookie) { q.Set("state", "nope") },
		"provider": func(q url.Values, ck *http.Cookie) {
			q.Set("error", "access_denied")
		},
		"code": func(q url.Values, ck *http.Cookie) { q.Del("code") },
	}
	for kind, tamper := range cases {
		_, _, err := run(t, c, p, "", tamper)
		if sso.Kind(err) != kind {
			t.Errorf("%s: got %v", kind, err)
		}
	}
	p.NoIDToken = true
	if _, _, err := run(t, c, p, "", nil); sso.Kind(err) != "id_token" {
		t.Errorf("no id_token: %v", err)
	}
	p.NoIDToken, p.TokenStatus = false, 400
	if _, _, err := run(t, c, p, "", nil); sso.Kind(err) != "token" {
		t.Errorf("token refused: %v", err)
	}
	p.TokenStatus, p.Secret = 0, "changed" // the app sends the wrong secret
	if _, _, err := run(t, c, p, "", nil); sso.Kind(err) != "token" {
		t.Errorf("wrong secret: %v", err)
	}
}

func TestNotReadyAndNoRedirects(t *testing.T) {
	// A discovery address that redirects is not followed (S-OIDC-6).
	srv := httptest.NewServer(http.RedirectHandler("https://elsewhere.example/", http.StatusFound))
	defer srv.Close()
	c, err := sso.New(sso.Config{Issuer: srv.URL, ClientID: "app", RedirectURL: "http://a/cb"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Discover(context.Background()); err == nil {
		t.Fatal("a redirect must not be followed")
	}
	if _, err := c.Begin(httptest.NewRecorder(), "", false); !errors.Is(err, sso.ErrNotReady) || c.Ready() {
		t.Fatalf("Begin before discovery: %v", err)
	}
}
