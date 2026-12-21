package web

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"

	"hhub/internal/core"
	"hhub/internal/signin"
	"hhub/internal/signin/ssotest"
)

// Tests for AoN Sign-In 2.0.1 section 11 (S-OIDC-*) against a fake provider.

// ssoBrowser is a browser that follows no redirect, so the test sees each one (to the provider and back).
func ssoBrowser() *http.Client {
	j, _ := cookiejar.New(nil)
	return &http.Client{Jar: j, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func get(t *testing.T, cl *http.Client, u string) (int, string, string) {
	t.Helper()
	resp, err := cl.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// viaProvider goes from a provider address to the app's callback, as the browser does after signing in there,
// and returns where the app sends the browser next.
func viaProvider(t *testing.T, c *tc, cl *http.Client, p *ssotest.Provider, to string) string {
	t.Helper()
	if !strings.HasPrefix(to, p.URL+"/authorize?") {
		t.Fatalf("not sent to the provider: %q", to)
	}
	nf := &http.Client{Jar: cl.Jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	code, loc, body := get(t, nf, c.srv.URL+"/auth/oidc/callback?"+p.Authorize(t, to).Encode())
	if code != http.StatusSeeOther {
		t.Fatalf("callback %d %.200s", code, body)
	}
	return loc
}

// ssoSignIn starts a single sign-on in a new browser and returns the browser and where the callback sent it.
func ssoSignIn(t *testing.T, c *tc, p *ssotest.Provider) (*http.Client, string) {
	t.Helper()
	cl := ssoBrowser()
	code, to, _ := get(t, cl, c.srv.URL+"/auth/oidc/start")
	if code != http.StatusSeeOther {
		t.Fatalf("start %d", code)
	}
	return cl, viaProvider(t, c, cl, p, to)
}

func turnOnSSO(t *testing.T, c *tc, providerTwoFactor bool) *ssotest.Provider {
	t.Helper()
	p := ssotest.New(t, "household-hub", "test-secret")
	cl, err := signin.NewSSO(signin.SSOConfig{Issuer: p.URL, ClientID: p.ClientID, ClientSecret: p.Secret,
		RedirectURL: c.srv.URL + "/auth/oidc/callback", ProviderTwoFactor: providerTwoFactor})
	if err != nil {
		t.Fatal(err)
	}
	cl.Cookie = "hhub_oidc"
	if err := cl.Discover(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.sv.SSO = cl
	return p
}

// S-OIDC-10: without the settings there is no button and the routes answer 404.
func TestSSOOffByDefault(t *testing.T) {
	c, _ := newTC(t)
	c.claim(c.c)
	if _, st := c.do(c.c, "GET", "/api/state", nil, nil); st["sso"] != false {
		t.Errorf("state %v", st)
	}
	for _, p := range []string{"/auth/oidc/start", "/auth/oidc/callback?state=x&code=y"} {
		if code, _, _ := get(t, c.c, c.srv.URL+p); code != 404 {
			t.Errorf("%s: %d", p, code)
		}
	}
	if code, _ := c.do(c.c, "POST", "/api/me/sso/link", map[string]string{"Password": testPW, "Code": "123456"}, nil); code != 404 {
		t.Errorf("link: %d", code)
	}
	if _, tf := c.do(c.c, "GET", "/api/me/2fa", nil, nil); tf["sso"] != false || tf["sso_can_link"] != nil {
		t.Errorf("2fa %v", tf)
	}
}

// S-OIDC-8: hand bind of the admin, then single sign-on with this app's own code.
func TestSSOHandBindAndSignIn(t *testing.T) {
	c, s := newTC(t)
	c.claim(c.c)
	p := turnOnSSO(t, c, false)
	if _, st := c.do(c.c, "GET", "/api/state", nil, nil); st["sso"] != true {
		t.Errorf("state %v", st)
	}

	// nobody is linked: single sign-on is refused, never matched by name
	p.Sub = "mom"
	if _, loc := ssoSignIn(t, c, p); loc != "/?sso=unknown" {
		t.Errorf("unlinked sign-in went to %q", loc)
	}

	// linking needs the second step on, the password and a current code (not a backup code)
	if code, r := c.do(c.c, "POST", "/api/me/sso/link", map[string]string{"Password": testPW, "Code": "123456"}, nil); code != 400 || !strings.Contains(r["error"].(string), "two-step") {
		t.Errorf("link without second step: %d %v", code, r)
	}
	secret, backups, now := turnOn(t, c, c.c)
	if code, _ := c.do(c.c, "POST", "/api/me/sso/link", map[string]string{"Password": testPW, "Code": backups[0]}, nil); code != 400 {
		t.Error("linked with a backup code")
	}
	if code, _ := c.do(c.c, "POST", "/api/me/sso/link", map[string]string{"Password": "wrong-password-1", "Code": codeAt(secret, now)}, nil); code != 400 {
		t.Error("linked with a wrong password")
	}
	// a member who is not an admin cannot link
	kid, _ := s.CreateUser("kid", "Kid", testPW, core.RoleKid, "")
	_ = kid
	kc := client()
	c.login(kc, "kid", testPW)
	if code, _ := c.do(kc, "POST", "/api/me/sso/link", map[string]string{"Password": testPW, "Code": "123456"}, nil); code != 403 {
		t.Errorf("kid link: %d", code)
	}

	code, r := c.do(c.c, "POST", "/api/me/sso/link", map[string]string{"Password": testPW, "Code": codeAt(secret, now)}, nil)
	if code != 200 {
		t.Fatalf("link %d %v", code, r)
	}
	// the round-trip binds only in the browser that started it (the binding cookie and the session)
	other := ssoBrowser()
	if code, loc, _ := get(t, other, c.srv.URL+"/auth/oidc/callback?"+p.Authorize(t, r["url"].(string)).Encode()); code != 303 || loc != "/?sso=failed" {
		t.Errorf("foreign callback: %d %q", code, loc)
	}
	if s.OIDCKey(1) != "" {
		t.Fatal("bound by a foreign callback")
	}
	code, r = c.do(c.c, "POST", "/api/me/sso/link", map[string]string{"Password": testPW, "Code": codeAt(secret, now+1)}, nil)
	if code != 200 {
		t.Fatalf("link again %d %v", code, r)
	}
	if loc := viaProvider(t, c, c.c, p, r["url"].(string)); loc != "/?sso=linked" {
		t.Fatalf("link went to %q", loc)
	}
	if _, tf := c.do(c.c, "GET", "/api/me/2fa", nil, nil); tf["sso_linked"] != true {
		t.Errorf("2fa %v", tf)
	}

	// single sign-on now asks for this app's code (OIDC_PROVIDER_2FA off)
	s.DB.Exec(`UPDATE users SET totp_step=? WHERE username='mom'`, now-1) // let the test reuse a step
	cl, loc := ssoSignIn(t, c, p)
	if loc != "/" {
		t.Fatalf("sso sign-in went to %q", loc)
	}
	if code, _ := c.do(cl, "GET", "/api/me", nil, nil); code != 401 {
		t.Error("signed in before the code")
	}
	if _, st := c.do(cl, "GET", "/api/state", nil, nil); st["second_step"] != true {
		t.Errorf("state %v", st)
	}
	if code, _ := c.do(cl, "POST", "/api/login/code", map[string]string{"Code": codeAt(secret, now)}, nil); code != 200 {
		t.Fatal("code after single sign-on refused")
	}
	if code, _ := c.do(cl, "GET", "/api/me", nil, nil); code != 200 {
		t.Fatal("not signed in after single sign-on and code")
	}
	// a session made by single sign-on cannot link or relink
	if code, r := c.do(cl, "POST", "/api/me/sso/link", map[string]string{"Password": testPW, "Code": codeAt(secret, now+1)}, nil); code != 400 || !strings.Contains(r["error"].(string), "password") {
		t.Errorf("link from an sso session: %d %v", code, r)
	}

	// unlinking needs the password and a current code; then single sign-on is refused again
	if code, _ := c.do(c.c, "POST", "/api/me/sso/unlink", map[string]string{"Password": testPW}, nil); code != 400 {
		t.Error("unlinked without a code")
	}
	s.DB.Exec(`UPDATE users SET totp_step=? WHERE username='mom'`, now-1)
	if code, _ := c.do(c.c, "POST", "/api/me/sso/unlink", map[string]string{"Password": testPW, "Code": codeAt(secret, now)}, nil); code != 200 {
		t.Fatal("unlink refused")
	}
	if _, loc := ssoSignIn(t, c, p); loc != "/?sso=unknown" {
		t.Errorf("sign-in after unlink went to %q", loc)
	}
}

// With OIDC_PROVIDER_2FA on, the provider's second factor stands in for this app's code.
func TestSSOProviderTwoFactor(t *testing.T) {
	c, s := newTC(t)
	c.claim(c.c)
	p := turnOnSSO(t, c, true)
	secret, _, now := turnOn(t, c, c.c)
	_, r := c.do(c.c, "POST", "/api/me/sso/link", map[string]string{"Password": testPW, "Code": codeAt(secret, now)}, nil)
	if loc := viaProvider(t, c, c.c, p, r["url"].(string)); loc != "/?sso=linked" {
		t.Fatalf("link went to %q", loc)
	}
	cl, loc := ssoSignIn(t, c, p)
	if loc != "/" {
		t.Fatalf("went to %q", loc)
	}
	if code, _ := c.do(cl, "GET", "/api/me", nil, nil); code != 200 {
		t.Fatal("not signed in")
	}
	var src string
	s.DB.QueryRow(`SELECT source FROM sessions ORDER BY created DESC, rowid DESC LIMIT 1`).Scan(&src)
	if src != core.SourceSSO {
		t.Errorf("session source %q", src)
	}
}
