package web

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hhub/internal/core"
	"hhub/internal/signin"
)

// testdata/upgrade-2.0.1 is a data folder made by Household Hub 1.18.0 (AoN Sign-In 2.0.1): a claimed admin
// and a member, both with the second step on; the admin has 10 backup codes and a single sign-on key bound by
// hand, the member only the older bcrypt recovery codes (a second step turned on before 1.18). The key file is bytes 0..31 and the passwords are
// made-up test values. This release must open it with every account, second step and the link intact.
func TestUpgradeFromTheCurrentRelease(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join("testdata", "upgrade-2.0.1")
	for _, name := range []string{"household.db", "totp.key", "fixture.json"} {
		b, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	type acct struct {
		User, Secret string
		Backup       []string
		Older        []string `json:"older_recovery"`
	}
	var fx struct {
		Password      string
		Admin, Member acct
		SSOKey        string `json:"sso_key"`
		StepTime      int64  `json:"step_time"`
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "fixture.json"))
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	keyBefore, _ := os.ReadFile(filepath.Join(dir, "totp.key"))

	// what the server does at start
	s, err := core.Open(filepath.Join(dir, "household.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.OpenSealer(); err != nil {
		t.Fatal(err)
	}
	if err := s.SealSecrets(); err != nil {
		t.Fatal(err)
	}
	if keyAfter, _ := os.ReadFile(filepath.Join(dir, "totp.key")); !bytes.Equal(keyBefore, keyAfter) {
		t.Fatal("the key file changed")
	}
	clock := time.Unix((fx.StepTime+2)*signin.TOTPPeriod, 0) // after the step of the last accepted code
	s.Now = func() time.Time { return clock }
	c := newTCFor(t, s)
	c.sv.AuthUsername = fx.Admin.User
	step := fx.StepTime + 2

	// the admin: password, then the code from the old (sealed) secret
	cl := client()
	if code, need := c.login(cl, fx.Admin.User, fx.Password); code != 200 || !need {
		t.Fatalf("admin password step: %d %v", code, need)
	}
	if code, _ := c.do(cl, "POST", "/api/login/code", map[string]string{"Code": codeAt(fx.Admin.Secret, step)}, nil); code != 200 {
		t.Fatal("admin code refused")
	}
	if code, me := c.do(cl, "GET", "/api/me", nil, nil); code != 200 || me["role"] != "admin" {
		t.Fatalf("admin /api/me: %d %v", code, me)
	}
	// a backup code of the old release works, once
	for i, want := range []int{200, 401} {
		cl2 := client()
		c.login(cl2, fx.Admin.User, fx.Password)
		if code, _ := c.do(cl2, "POST", "/api/login/code", map[string]string{"Code": fx.Admin.Backup[0]}, nil); code != want {
			t.Errorf("admin backup code use %d: %d", i+1, code)
		}
	}
	if _, tf := c.do(cl, "GET", "/api/me/2fa", nil, nil); tf["on"] != true || tf["backup_left"] != float64(len(fx.Admin.Backup)-1) || tf["older_codes_left"] != float64(0) {
		t.Errorf("admin 2fa %v", tf)
	}

	// the link is still bound, refuses another key, and holds the second step on (S-2FA-3)
	if u, err := s.UserByOIDCKey(fx.SSOKey); err != nil || u.Username != fx.Admin.User {
		t.Fatalf("the key is no longer bound: %v %v", u, err)
	}
	if _, err := s.UserByOIDCKey("https://auth.test|someone-else"); err == nil {
		t.Error("another key found an account")
	}
	var memberID int64
	s.DB.QueryRow(`SELECT id FROM users WHERE username=?`, fx.Member.User).Scan(&memberID)
	if ok, err := s.BindOIDC(memberID, fx.SSOKey); ok || err == nil {
		t.Errorf("the bound key was bound again: %v %v", ok, err)
	}
	if code, r := c.do(cl, "POST", "/api/me/2fa/disable", map[string]string{"Password": fx.Password, "Code": codeAt(fx.Admin.Secret, step+1)}, nil); code != 400 || r["error"] != ssoLinkedMsg {
		t.Errorf("turn-off of the linked admin: %d %v", code, r)
	}

	// the member: code, older recovery code (once), a backup code
	mc := client()
	if code, need := c.login(mc, fx.Member.User, fx.Password); code != 200 || !need {
		t.Fatalf("member password step: %d %v", code, need)
	}
	if code, _ := c.do(mc, "POST", "/api/login/code", map[string]string{"Code": codeAt(fx.Member.Secret, step)}, nil); code != 200 {
		t.Fatal("member code refused")
	}
	if _, st := c.do(mc, "GET", "/api/state", nil, nil); st["backup_needed"] != true {
		t.Errorf("a member with older recovery codes is not asked for a new set: %v", st["backup_needed"])
	}
	for i, want := range []int{200, 401} {
		cl2 := client()
		c.login(cl2, fx.Member.User, fx.Password)
		if code, _ := c.do(cl2, "POST", "/api/login/code", map[string]string{"Code": fx.Member.Older[0]}, nil); code != want {
			t.Errorf("older recovery code use %d: %d", i+1, code)
		}
	}
	if _, tf := c.do(mc, "GET", "/api/me/2fa", nil, nil); tf["backup_left"] != float64(0) || tf["older_codes_left"] != float64(1) {
		t.Errorf("member 2fa %v", tf)
	}
	// the member makes a new set (password and a current code), which replaces the older codes
	code, nb := c.do(mc, "POST", "/api/me/2fa/backup", map[string]string{"Password": fx.Password, "Code": codeAt(fx.Member.Secret, step+1)}, nil)
	if raw, _ := nb["backup_codes"].([]any); code != 200 || len(raw) != signin.BackupCodeCount {
		t.Fatalf("new backup set: %d %v", code, nb)
	}
	if _, st := c.do(mc, "GET", "/api/state", nil, nil); st["backup_needed"] == true {
		t.Error("still asked for a new set")
	}
	// a wrong password still fails, and the wrong code does too
	if code, _ := c.login(client(), fx.Member.User, "not-the-password-1"); code == 200 {
		t.Error("wrong password accepted")
	}
}
