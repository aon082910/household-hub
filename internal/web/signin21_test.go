package web

import (
	"strconv"
	"strings"
	"testing"

	"hhub/internal/core"
	"hhub/internal/signin"
)

// Tests for AoN Sign-In 2.1.0: S-2FA-3 (second step off while single sign-on is linked) and the demoted-admin
// case (S-OIDC-8).

const ssoLinkedMsg = "Remove the single sign-on link first."

// S-2FA-3: turning the second step off is refused while the account is linked, by the account and by an admin;
// removing the link first allows it again.
func TestTurnOffRefusedWhileSSOLinked(t *testing.T) {
	c, s := newTC(t)
	c.claim(c.c)
	p := turnOnSSO(t, c, false)
	secret, backups, now := turnOn(t, c, c.c)
	_, r := c.do(c.c, "POST", "/api/me/sso/link", map[string]string{"Password": testPW, "Code": codeAt(secret, now)}, nil)
	if loc := viaProvider(t, c, c.c, p, r["url"].(string)); loc != "/?sso=linked" {
		t.Fatalf("link went to %q", loc)
	}

	// the account itself
	code, r := c.do(c.c, "POST", "/api/me/2fa/disable", map[string]string{"Password": testPW, "Code": codeAt(secret, now+1)}, nil)
	if code != 400 || r["error"] != ssoLinkedMsg {
		t.Fatalf("own turn-off while linked: %d %v", code, r)
	}
	if !s.TwoStepOn(1) || s.OIDCKey(1) == "" {
		t.Fatal("the refused turn-off changed the account")
	}
	// a backup code does not get round it either
	if code, r := c.do(c.c, "POST", "/api/me/2fa/disable", map[string]string{"Password": testPW, "Code": backups[0]}, nil); code != 400 || r["error"] != ssoLinkedMsg {
		t.Fatalf("turn-off with a backup code while linked: %d %v", code, r)
	}
	if !s.TwoStepOn(1) {
		t.Fatal("turned off with a backup code while linked")
	}

	// an admin for another account: dad is a second admin, linked by hand
	dad, err := s.CreateUser("dad", "Dad", testPW, core.RoleAdmin, "")
	if err != nil {
		t.Fatal(err)
	}
	setup, err := s.StartTwoStep(dad)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnableTwoStep(dad, codeAt(setup.Secret, now-1)); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.BindOIDC(dad.ID, signin.SubjectKey(p.URL, "dad")); !ok || err != nil {
		t.Fatalf("bind dad: %v %v", ok, err)
	}
	path := "/api/users/" + strconv.FormatInt(dad.ID, 10)
	code, r = c.do(c.c, "PUT", path, map[string]any{"Role": "admin", "Active": true, "Reset2FA": true}, nil)
	if code != 400 || r["error"] != ssoLinkedMsg {
		t.Fatalf("admin turn-off for a linked account: %d %v", code, r)
	}
	if !s.TwoStepOn(dad.ID) || s.OIDCKey(dad.ID) == "" {
		t.Fatal("the refused admin reset changed the account")
	}
	// and nothing else in that request was applied (role change rides along with a refused reset)
	code, r = c.do(c.c, "PUT", path, map[string]any{"Role": "kid", "Active": true, "Reset2FA": true}, nil)
	if code != 400 {
		t.Fatalf("admin reset with a role change: %d %v", code, r)
	}
	if u, _ := s.GetUser(dad.ID); u.Role != core.RoleAdmin {
		t.Errorf("role changed to %q by a refused request", u.Role)
	}

	// unlinking first allows it again, for both
	s.DB.Exec(`UPDATE users SET totp_step=? WHERE username='mom'`, now-1)
	if code, _ := c.do(c.c, "POST", "/api/me/sso/unlink", map[string]string{"Password": testPW, "Code": codeAt(secret, now)}, nil); code != 200 {
		t.Fatal("unlink refused")
	}
	if code, r := c.do(c.c, "POST", "/api/me/2fa/disable", map[string]string{"Password": testPW, "Code": codeAt(secret, now+1)}, nil); code != 200 {
		t.Fatalf("turn-off after unlink: %d %v", code, r)
	}
	if s.TwoStepOn(1) {
		t.Error("still on")
	}
	if err := s.UnbindOIDC(dad.ID); err != nil {
		t.Fatal(err)
	}
	if code, r := c.do(c.c, "PUT", path, map[string]any{"Role": "admin", "Active": true, "Reset2FA": true}, nil); code != 200 {
		t.Fatalf("admin reset after unlink: %d %v", code, r)
	}
	if s.TwoStepOn(dad.ID) {
		t.Error("dad still on")
	}
}

// S-OIDC-8 (2.0.2): the key was bound by hand, so a demoted admin still gives this app's code after single
// sign-on, and can still remove the link (also with the form hidden for non-admins).
func TestDemotedAdminKeepsSecondStep(t *testing.T) {
	c, s := newTC(t)
	c.claim(c.c)
	p := turnOnSSO(t, c, false)
	dad, err := s.CreateUser("dad", "Dad", testPW, core.RoleAdmin, "")
	if err != nil {
		t.Fatal(err)
	}
	setup, err := s.StartTwoStep(dad)
	if err != nil {
		t.Fatal(err)
	}
	now := freshStep(t)
	if _, err := s.EnableTwoStep(dad, codeAt(setup.Secret, now-1)); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.BindOIDC(dad.ID, signin.SubjectKey(p.URL, "dad")); !ok || err != nil {
		t.Fatalf("bind: %v %v", ok, err)
	}
	// mom demotes dad; the link stays
	if code, r := c.do(c.c, "PUT", "/api/users/"+strconv.FormatInt(dad.ID, 10), map[string]any{"Role": "adult", "Active": true}, nil); code != 200 {
		t.Fatalf("demote: %d %v", code, r)
	}
	if s.OIDCKey(dad.ID) == "" {
		t.Fatal("the link went with the role")
	}
	// single sign-on as the demoted dad still asks for the code
	p.Sub = "dad"
	cl, loc := ssoSignIn(t, c, p)
	if loc != "/" {
		t.Fatalf("sso sign-in went to %q", loc)
	}
	if code, _ := c.do(cl, "GET", "/api/me", nil, nil); code != 401 {
		t.Fatal("a demoted admin got in without the code")
	}
	if code, _ := c.do(cl, "POST", "/api/login/code", map[string]string{"Code": codeAt(setup.Secret, now)}, nil); code != 200 {
		t.Fatal("code refused")
	}
	// the link and its form are still there for him, and turning the second step off is refused
	_, tf := c.do(cl, "GET", "/api/me/2fa", nil, nil)
	if tf["sso_linked"] != true || tf["sso_can_link"] != true {
		t.Errorf("2fa %v", tf)
	}
	if code, r := c.do(cl, "POST", "/api/me/2fa/disable", map[string]string{"Password": testPW, "Code": codeAt(setup.Secret, now+1)}, nil); code != 400 || r["error"] != ssoLinkedMsg {
		t.Fatalf("turn-off while linked: %d %v", code, r)
	}
	if code, _ := c.do(cl, "POST", "/api/me/sso/link", map[string]string{"Password": testPW, "Code": codeAt(setup.Secret, now+1)}, nil); code != 403 {
		t.Errorf("a demoted admin can start a link: %d", code)
	}
	if code, r := c.do(cl, "POST", "/api/me/sso/unlink", map[string]string{"Password": testPW, "Code": codeAt(setup.Secret, now+1)}, nil); code != 200 {
		t.Fatalf("unlink by the demoted admin: %d %v", code, r)
	}
	if s.OIDCKey(dad.ID) != "" {
		t.Error("still linked")
	}
	// a second unlink says so
	if code, r := c.do(cl, "POST", "/api/me/sso/unlink", map[string]string{"Password": testPW, "Code": "123456"}, nil); code != 400 || !strings.Contains(r["error"].(string), "not linked") {
		t.Errorf("unlink twice: %d %v", code, r)
	}
}

// S-RATE-4: 50 failures from one address block it for every name, also a name it has not tried.
func TestAddressCapBlocksEveryName(t *testing.T) {
	c, _ := newTC(t)
	c.claim(c.c)
	for i := 0; i < 50; i++ {
		c.login(client(), "guess"+strconv.Itoa(i), "wrong-password-123")
	}
	if code, _ := c.login(client(), "mom", testPW); code != 429 {
		t.Errorf("right password from a blocked address: %d, want 429", code)
	}
}

// A linked admin who lost the phone: a backup code unlinks, then a backup code turns the second step off.
func TestLinkedAdminLostPhone(t *testing.T) {
	c, s := newTC(t)
	c.claim(c.c)
	p := turnOnSSO(t, c, false)
	secret, backups, now := turnOn(t, c, c.c)
	_, r := c.do(c.c, "POST", "/api/me/sso/link", map[string]string{"Password": testPW, "Code": codeAt(secret, now)}, nil)
	if loc := viaProvider(t, c, c.c, p, r["url"].(string)); loc != "/?sso=linked" {
		t.Fatalf("link went to %q", loc)
	}
	if code, r := c.do(c.c, "POST", "/api/me/2fa/disable", map[string]string{"Password": testPW, "Code": backups[0]}, nil); code != 400 || r["error"] != ssoLinkedMsg {
		t.Fatalf("turn-off while linked: %d %v", code, r)
	}
	if code, r := c.do(c.c, "POST", "/api/me/sso/unlink", map[string]string{"Password": testPW, "Code": backups[0]}, nil); code != 200 {
		t.Fatalf("unlink with a backup code: %d %v", code, r)
	}
	if code, r := c.do(c.c, "POST", "/api/me/2fa/disable", map[string]string{"Password": testPW, "Code": backups[1]}, nil); code != 200 {
		t.Fatalf("turn-off after unlink: %d %v", code, r)
	}
	if s.TwoStepOn(1) || s.OIDCKey(1) != "" {
		t.Error("still on or linked")
	}
}
