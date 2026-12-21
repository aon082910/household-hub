package web

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"hhub/internal/core"
	"hhub/internal/signin"
)

// Tests for AoN Sign-In 2.0.1 section 12 (S-2FA-1 to S-2FA-7). Rule IDs point at SPEC.md in aon-signin.

// freshStep waits until at least 5 seconds are left in the current 30-second step, so codes for step-1, step
// and step+1 all stay valid while a test uses them, and returns the step.
func freshStep(t *testing.T) int64 {
	t.Helper()
	for time.Now().Unix()%signin.TOTPPeriod > signin.TOTPPeriod-5 {
		time.Sleep(200 * time.Millisecond)
	}
	return signin.TOTPStep(time.Now())
}

func codeAt(secret string, step int64) string {
	return signin.TOTPCode(secret, time.Unix(step*signin.TOTPPeriod, 0))
}

// turnOn turns two-step sign-in on for the signed-in client and returns the secret and the backup codes. It
// uses the code of step-1, so the test can use step and step+1 next.
func turnOn(t *testing.T, c *tc, cl *http.Client) (string, []string, int64) {
	t.Helper()
	_, st := c.do(cl, "POST", "/api/me/2fa/start", nil, nil)
	secret, _ := st["secret"].(string)
	if secret == "" || !strings.HasPrefix(st["qr"].(string), "data:image/png;base64,") || !strings.HasPrefix(st["uri"].(string), "otpauth://totp/") {
		t.Fatalf("start %v", st)
	}
	now := freshStep(t)
	code, en := c.do(cl, "POST", "/api/me/2fa/enable", map[string]string{"Code": codeAt(secret, now-1)}, nil)
	raw, _ := en["backup_codes"].([]any)
	if code != 200 || len(raw) != signin.BackupCodeCount {
		t.Fatalf("enable %d %v", code, en)
	}
	var codes []string
	for _, x := range raw {
		codes = append(codes, x.(string))
	}
	return secret, codes, now
}

// login signs in with the password; it reports whether a code is asked for.
func (c *tc) login(cl *http.Client, name, pw string) (int, bool) {
	code, r := c.do(cl, "POST", "/api/login", map[string]string{"Username": name, "Password": pw}, nil)
	return code, r["need_code"] == true
}

func TestTwoStepLoginAndAudit(t *testing.T) {
	c, s := newTC(t)
	if c.claim(c.c) != 200 {
		t.Fatal("claim")
	}
	if code, _ := c.do(c.c, "POST", "/api/me/2fa/enable", map[string]string{"Code": "000000"}, nil); code != 400 {
		t.Error("enable without a started key")
	}
	secret, backups, now := turnOn(t, c, c.c)
	if b := backups[0]; len(b) != 19 || strings.Count(b, "-") != 3 {
		t.Errorf("backup code format %q", b)
	}
	// the secret is sealed at rest (S-2FA-2)
	var stored string
	s.DB.QueryRow(`SELECT totp_secret FROM users WHERE username='mom'`).Scan(&stored)
	if !strings.HasPrefix(stored, "gcm1:") || strings.Contains(stored, secret) {
		t.Errorf("secret stored as %q", stored)
	}
	if fi, err := os.Stat(s.KeyFile()); err != nil || fi.Size() != 32 {
		t.Errorf("key file %v %v", fi, err)
	}

	// password alone no longer signs in; the pending step is in an HttpOnly cookie
	cl := client()
	if code, need := c.login(cl, "mom", testPW); code != 200 || !need {
		t.Fatalf("login %d %v", code, need)
	}
	if code, _ := c.do(cl, "GET", "/api/me", nil, nil); code != 401 {
		t.Error("signed in without the code")
	}
	if _, st := c.do(cl, "GET", "/api/state", nil, nil); st["second_step"] != true {
		t.Errorf("state %v", st)
	}
	// the code from the step used to turn it on is refused (no replay, S-2FA-1)
	if code, _ := c.do(cl, "POST", "/api/login/code", map[string]string{"Code": codeAt(secret, now-1)}, nil); code != 401 {
		t.Error("used code accepted again")
	}
	if code, _ := c.do(cl, "POST", "/api/login/code", map[string]string{"Code": codeAt(secret, now)}, nil); code != 200 {
		t.Fatal("right code refused")
	}
	if code, _ := c.do(cl, "GET", "/api/me", nil, nil); code != 200 {
		t.Error("not signed in after the code")
	}
	// the same code on a new pending step is refused (S-2FA-1)
	cl2 := client()
	c.login(cl2, "mom", testPW)
	if code, _ := c.do(cl2, "POST", "/api/login/code", map[string]string{"Code": codeAt(secret, now)}, nil); code != 401 {
		t.Error("replayed code accepted")
	}
	// a backup code works once (S-2FA-4)
	for i, want := range []int{200, 401} {
		cl3 := client()
		c.login(cl3, "mom", testPW)
		if code, _ := c.do(cl3, "POST", "/api/login/code", map[string]string{"Code": strings.ToLower(backups[0])}, nil); code != want {
			t.Errorf("backup use %d: %d", i+1, code)
		}
	}
	_, st := c.do(c.c, "GET", "/api/me/2fa", nil, nil)
	if st["on"] != true || st["backup_left"] != float64(9) || st["sso"] != false {
		t.Errorf("2fa state %v", st)
	}
	// change log has sign-ins and the 2fa change, never passwords or codes
	_, au := c.do(c.c, "GET", "/api/audit", nil, nil)
	list, _ := au["list"].([]any)
	joined := ""
	for _, e := range list {
		joined += e.(map[string]any)["action"].(string) + "|" + e.(map[string]any)["item"].(string) + ";"
	}
	if !strings.Contains(joined, "signed in") || !strings.Contains(joined, "two-step sign-in turned on") || !strings.Contains(joined, "backup code") ||
		strings.Contains(joined, testPW) || strings.Contains(joined, backups[0]) {
		t.Errorf("audit %s", joined)
	}
}

// S-2FA-5: the right password counts as a try and is not cleared before a right code; 5 wrong codes end the
// pending step.
func TestTwoStepLimits(t *testing.T) {
	c, _ := newTC(t)
	c.claim(c.c)
	secret, _, now := turnOn(t, c, c.c)

	cl := client()
	c.login(cl, "mom", testPW)
	for i := 0; i < signin.MaxSecondStepTries; i++ {
		if code, _ := c.do(cl, "POST", "/api/login/code", map[string]string{"Code": "000000"}, nil); code != 401 {
			t.Fatalf("wrong code %d: %d", i+1, code)
		}
	}
	// the step ended: even the right code needs the password again
	if code, _ := c.do(cl, "POST", "/api/login/code", map[string]string{"Code": codeAt(secret, now)}, nil); code != 401 {
		t.Error("code accepted after 5 wrong ones")
	}
	// 1 password step + 5 wrong codes = 6 tries; 3 more password steps reach 9, the 4th makes 10: blocked
	for i := 0; i < 4; i++ {
		c.login(client(), "mom", testPW)
	}
	cl2 := client()
	if code, _ := c.login(cl2, "mom", testPW); code != 429 {
		t.Errorf("not blocked after 10 tries: %d", code)
	}
}

// S-2FA-3, S-2FA-4: turning off needs the password and a code; a new set of backup codes needs a current
// authenticator code (not a backup code) and replaces the old set.
func TestTwoStepOffAndNewSet(t *testing.T) {
	c, _ := newTC(t)
	c.claim(c.c)
	secret, backups, now := turnOn(t, c, c.c)
	if code, _ := c.do(c.c, "POST", "/api/me/2fa/backup", map[string]string{"Password": testPW, "Code": backups[1]}, nil); code != 400 {
		t.Error("new set made with a backup code")
	}
	code, r := c.do(c.c, "POST", "/api/me/2fa/backup", map[string]string{"Password": testPW, "Code": codeAt(secret, now)}, nil)
	if code != 200 || len(r["backup_codes"].([]any)) != 10 {
		t.Fatalf("new set %d %v", code, r)
	}
	cl := client()
	c.login(cl, "mom", testPW)
	if code, _ := c.do(cl, "POST", "/api/login/code", map[string]string{"Code": backups[2]}, nil); code != 401 {
		t.Error("code from the old set still works")
	}
	if code, _ := c.do(c.c, "POST", "/api/me/2fa/disable", map[string]string{"Password": testPW}, nil); code != 400 {
		t.Error("turned off without a code")
	}
	if code, _ := c.do(c.c, "POST", "/api/me/2fa/disable", map[string]string{"Password": "wrong-password-123", "Code": codeAt(secret, now+1)}, nil); code != 400 {
		t.Error("turned off with a wrong password")
	}
	if code, _ := c.do(c.c, "POST", "/api/me/2fa/disable", map[string]string{"Password": testPW, "Code": r["backup_codes"].([]any)[0].(string)}, nil); code != 200 {
		t.Error("turning off with password and backup code refused")
	}
	if _, need := c.login(client(), "mom", testPW); need {
		t.Error("still asks for a code")
	}
}

// An account from Household Hub before 1.18: plain secret, 8 bcrypt recovery codes, no step saved. The secret
// still works and is sealed at start; an older code works once; the member is asked to make a new set.
func TestTwoStepFromOlderVersion(t *testing.T) {
	c, s := newTC(t)
	c.claim(c.c)
	secret := signin.NewTOTPSecret()
	old := "ABCDE-12345"
	h, _ := bcrypt.GenerateFromPassword([]byte(old), bcrypt.MinCost)
	h2, _ := bcrypt.GenerateFromPassword([]byte("FFFFF-00000"), bcrypt.MinCost)
	if _, err := s.DB.Exec(`UPDATE users SET totp_on=1, totp_secret=?, recovery=? WHERE username='mom'`, secret, string(h)+" "+string(h2)); err != nil {
		t.Fatal(err)
	}
	_, st := c.do(c.c, "GET", "/api/state", nil, nil)
	if st["backup_needed"] != true {
		t.Errorf("not asked for a new set: %v", st)
	}
	_, tf := c.do(c.c, "GET", "/api/me/2fa", nil, nil)
	if tf["backup_left"] != float64(0) || tf["older_codes_left"] != float64(2) {
		t.Errorf("2fa %v", tf)
	}
	// the plain secret works before sealing
	now := freshStep(t)
	cl := client()
	c.login(cl, "mom", testPW)
	if code, _ := c.do(cl, "POST", "/api/login/code", map[string]string{"Code": codeAt(secret, now-1)}, nil); code != 200 {
		t.Fatal("old secret refused")
	}
	var stored string
	s.DB.QueryRow(`SELECT totp_secret FROM users WHERE username='mom'`).Scan(&stored)
	if !strings.HasPrefix(stored, "gcm1:") {
		t.Error("secret not sealed after use")
	}
	// an older recovery code, typed without the dash, works once
	for i, want := range []int{200, 401} {
		cl2 := client()
		c.login(cl2, "mom", testPW)
		if code, _ := c.do(cl2, "POST", "/api/login/code", map[string]string{"Code": "abcde12345"}, nil); code != want {
			t.Errorf("older code use %d: %d", i+1, code)
		}
	}
	// SealSecrets seals plain secrets at start
	s.DB.Exec(`UPDATE users SET totp_secret=? WHERE username='mom'`, secret)
	if err := s.SealSecrets(); err != nil {
		t.Fatal(err)
	}
	s.DB.QueryRow(`SELECT totp_secret FROM users WHERE username='mom'`).Scan(&stored)
	if !strings.HasPrefix(stored, "gcm1:") {
		t.Error("SealSecrets left a plain secret")
	}
	// a new set clears the older codes and the request to make one
	c.do(c.c, "POST", "/api/me/2fa/backup", map[string]string{"Password": testPW, "Code": codeAt(secret, now)}, nil)
	if _, st := c.do(c.c, "GET", "/api/state", nil, nil); st["backup_needed"] == true {
		t.Error("still asked for a new set")
	}
	if _, tf := c.do(c.c, "GET", "/api/me/2fa", nil, nil); tf["backup_left"] != float64(10) || tf["older_codes_left"] != float64(0) {
		t.Errorf("after new set %v", tf)
	}
}

// S-2FA-2: with the key file gone the sealed secret cannot be opened: codes fail, backup codes still work.
func TestLostKeyFailsClosed(t *testing.T) {
	dir := t.TempDir()
	s, err := core.Open(filepath.Join(dir, "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.OpenSealer(); err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUser("dad", "Dad", testPW, core.RoleAdult, "")
	if err != nil {
		t.Fatal(err)
	}
	setup, err := s.StartTwoStep(u)
	if err != nil {
		t.Fatal(err)
	}
	now := freshStep(t)
	backups, err := s.EnableTwoStep(u, codeAt(setup.Secret, now-1))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	os.Remove(filepath.Join(dir, "totp.key"))
	s2, err := core.Open(filepath.Join(dir, "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if err := s2.OpenSealer(); err != nil { // a new key file is made: the old secret cannot be opened
		t.Fatal(err)
	}
	if s2.CheckSecondStep(u.ID, codeAt(setup.Secret, now), true) {
		t.Error("code accepted without the key")
	}
	if !s2.CheckSecondStep(u.ID, backups[0], true) {
		t.Error("backup code refused")
	}
}

// S-2FA-1: many pending steps racing with one code: exactly one wins; the same for one backup code.
func TestCodeRace(t *testing.T) {
	s, err := core.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.OpenSealer(); err != nil {
		t.Fatal(err)
	}
	u, _ := s.CreateUser("dad", "Dad", testPW, core.RoleAdult, "")
	setup, _ := s.StartTwoStep(u)
	now := freshStep(t)
	backups, err := s.EnableTwoStep(u, codeAt(setup.Secret, now-1))
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{codeAt(setup.Secret, now), backups[3]} {
		var wins int
		var mu sync.Mutex
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if s.CheckSecondStep(u.ID, code, true) {
					mu.Lock()
					wins++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if wins != 1 {
			t.Errorf("code %q: %d wins, want 1", code, wins)
		}
	}
}

// S-SETUP-7: reset-password removes the secret, the backup codes and the single sign-on key.
func TestResetPasswordClearsTwoStep(t *testing.T) {
	c, s := newTC(t)
	c.claim(c.c)
	turnOn(t, c, c.c)
	s.DB.Exec(`UPDATE users SET oidc_key='https://id.example|u1' WHERE username='mom'`)
	if _, err := s.ResetPassword("mom"); err != nil {
		t.Fatal(err)
	}
	var sec, bj, rec string
	var on int
	var key *string
	s.DB.QueryRow(`SELECT totp_on, totp_secret, backup_codes, recovery, oidc_key FROM users WHERE username='mom'`).Scan(&on, &sec, &bj, &rec, &key)
	if on != 0 || sec != "" || bj != "" || rec != "" || key != nil {
		t.Errorf("left: on=%d sec=%q backup=%q rec=%q key=%v", on, sec, bj, rec, key)
	}
}
