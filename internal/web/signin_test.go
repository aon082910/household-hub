package web

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"hhub/internal/core"
)

// Tests for the AoN Sign-In Spec 1.0.2 migration. Rule IDs point at SPEC.md in aon082910/aon-signin.

// raw sends a request with only the headers given (no Origin, no X-AoN-Request, no JSON content type) and returns
// the status.
func (c *tc) raw(cl *http.Client, method, path, body string, hdr map[string]string) int {
	req, _ := http.NewRequest(method, c.srv.URL+path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := cl.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func (c *tc) claim(cl *http.Client) int {
	code, _ := c.do(cl, "POST", "/api/setup", map[string]string{"DisplayName": "Mom", "Password": testPW, "Password2": testPW, "Code": c.code}, nil)
	return code
}

// legacyUser adds a user the way Household Hub 1.16 stored it: a bcrypt hash.
func legacyUser(t *testing.T, s *core.Store, name, role, password string) int64 {
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.DB.Exec(`INSERT INTO users(username,display_name,color,role,pass_hash,ics_token,created) VALUES(?,?,?,?,?,?,?)`,
		name, name, "#4f7cff", role, string(h), strings.Repeat("a", 32)+name, "2026-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// legacyToken stores a token the way Household Hub 1.16 made them (64 hex characters, SHA-256 hex stored).
func legacyToken(t *testing.T, s *core.Store, uid int64, kind, tok string) {
	h := sha256.Sum256([]byte(tok))
	now := time.Now().UTC()
	if _, err := s.DB.Exec(`INSERT INTO sessions(token_hash,user_id,kind,label,created,expires,last_seen) VALUES(?,?,?,?,?,?,?)`,
		hex.EncodeToString(h[:]), uid, kind, "old", now.Format(time.RFC3339), now.Add(24*time.Hour).Format(time.RFC3339), now.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
}

func passHash(s *core.Store, name string) string {
	var h string
	s.DB.QueryRow(`SELECT pass_hash FROM users WHERE username=?`, name).Scan(&h)
	return h
}

// S-SETUP-1, 2, 5: an unclaimed install refuses first login without the code, and five wrong codes make a new one.
func TestSetupNeedsCode(t *testing.T) {
	c, s := newTC(t)
	first := c.code
	if first == "" || len(first) != 19 {
		t.Fatalf("no setup code announced: %q", first)
	}
	_, st := c.do(c.c, "GET", "/api/state", nil, nil)
	if st["setup_needed"] != true || st["setup_username"] != "mom" || st["setup_reset"] != false {
		t.Fatalf("state %v", st)
	}
	for _, p := range []string{"/api/state", "/", "/app.js", "/api/ping"} { // never on a page (S-SETUP-3)
		if b := body(t, c.srv.URL+p); strings.Contains(b, first) || strings.Contains(b, strings.ReplaceAll(first, "-", "")) {
			t.Fatal("setup code on", p)
		}
	}
	for _, code := range []string{"", "AAAA-BBBB-CCCC-DDDD"} {
		if got, _ := c.do(c.c, "POST", "/api/setup", map[string]string{"Password": testPW, "Password2": testPW, "Code": code}, nil); got != 401 {
			t.Errorf("setup with code %q: %d", code, got)
		}
	}
	if s.UserCount() != 0 {
		t.Fatal("a user was made without the code")
	}
	for i := 0; i < 3; i++ {
		c.do(c.c, "POST", "/api/setup", map[string]string{"Password": testPW, "Password2": testPW, "Code": "wrong"}, nil)
	}
	if c.code == first {
		t.Fatal("five wrong codes did not make a new code")
	}
	// lower case, spaces and O/I/L are read the S-SETUP-4 way
	typed := strings.ToLower(strings.ReplaceAll(c.code, "-", " "))
	if got, _ := c.do(c.c, "POST", "/api/setup", map[string]string{"DisplayName": "Mom", "Password": testPW, "Password2": testPW, "Code": typed}, nil); got != 200 {
		t.Fatal("setup with the new code", got)
	}
	u, err := s.Login("mom", testPW)
	if err != nil || u.Role != core.RoleAdmin {
		t.Fatal("claimed account", u, err)
	}
	if !strings.HasPrefix(passHash(s, "mom"), "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Error("new password not argon2id", passHash(s, "mom"))
	}
	// the code is used up
	if got, _ := c.do(client(), "POST", "/api/setup", map[string]string{"Password": testPW, "Password2": testPW, "Code": typed}, nil); got != 409 {
		t.Error("second claim", got)
	}
}

// S-SETUP-9, S-PASS-4: a too-short password (or a repeat that differs) keeps the code valid.
func TestSetupShortPasswordKeepsCode(t *testing.T) {
	c, s := newTC(t)
	code := c.code
	if got, _ := c.do(c.c, "POST", "/api/setup", map[string]string{"Password": "short-pw-1", "Password2": "short-pw-1", "Code": code}, nil); got != 400 {
		t.Fatal("short password", got)
	}
	if got, _ := c.do(c.c, "POST", "/api/setup", map[string]string{"Password": testPW, "Password2": testPW + "x", "Code": code}, nil); got != 400 {
		t.Fatal("repeat differs", got)
	}
	if c.code != code || s.UserCount() != 0 {
		t.Fatal("code changed or user made")
	}
	if got := c.claim(c.c); got != 200 {
		t.Fatal("claim with the same code after a failed try", got)
	}
}

// The live install: users made by 1.16 (bcrypt, admin not named AUTH_USERNAME) and their tokens keep working.
func TestClaimedInstallKeepsUsersAndTokens(t *testing.T) {
	c, s := newTC(t)
	joe := legacyUser(t, s, "joe", core.RoleAdmin, "old-pass") // 8 characters: allowed before 1.17
	kid := legacyUser(t, s, "kiddo", core.RoleKid, "kidpass1")
	c.sv.AuthUsername = "aon0829"
	_, st := c.do(c.c, "GET", "/api/state", nil, nil)
	if st["setup_needed"] != false {
		t.Fatal("claimed install asks for setup", st)
	}
	if got, _ := c.do(client(), "POST", "/api/setup", map[string]string{"Password": testPW, "Password2": testPW, "Code": c.code}, nil); got != 409 {
		t.Fatal("setup on a claimed install", got)
	}
	// existing sessions and tokens (old hex format) still work (S-SESS-3, S-TOK-1)
	webTok, devTok, agentTok := strings.Repeat("1a", 32), strings.Repeat("2b", 32), strings.Repeat("3c", 32)
	legacyToken(t, s, joe, "web", webTok)
	legacyToken(t, s, joe, "device", devTok)
	legacyToken(t, s, joe, "agent", agentTok)
	anon := &http.Client{}
	if got, _ := c.do(anon, "GET", "/api/me", nil, map[string]string{"Cookie": cookieName + "=" + webTok}); got != 200 {
		t.Error("old browser session", got)
	}
	if got, _ := c.do(anon, "POST", "/api/accounts", map[string]any{"name": "Joint"}, map[string]string{"Cookie": cookieName + "=" + webTok}); got != 200 {
		t.Error("old browser session write", got)
	}
	if got, _ := c.do(anon, "GET", "/api/notifications", nil, bearerHdr(devTok)); got != 200 {
		t.Error("old device token", got)
	}
	if got, _ := c.do(anon, "GET", "/api/accounts", nil, bearerHdr(devTok)); got != 403 {
		t.Error("old device token reached money", got)
	}
	if got, _ := c.do(anon, "GET", "/api/agent/brief", nil, bearerHdr(agentTok)); got != 200 {
		t.Error("old assistant token", got)
	}
	// the bcrypt passwords still sign in, and are saved as argon2id afterwards (S-PASS-2, S-PASS-3)
	for _, x := range []struct{ name, pw string }{{"joe", "old-pass"}, {"kiddo", "kidpass1"}} {
		if !strings.HasPrefix(passHash(s, x.name), "$2a$") {
			t.Fatal("fixture not bcrypt")
		}
		if got, _ := c.do(client(), "POST", "/api/login", map[string]string{"Username": x.name, "Password": x.pw}, nil); got != 200 {
			t.Errorf("%s login: %d", x.name, got)
		}
		if !strings.HasPrefix(passHash(s, x.name), "$argon2id$") {
			t.Errorf("%s not re-hashed: %s", x.name, passHash(s, x.name))
		}
		if got, _ := c.do(client(), "POST", "/api/login", map[string]string{"Username": x.name, "Password": x.pw}, nil); got != 200 {
			t.Errorf("%s login after re-hash: %d", x.name, got)
		}
	}
	_ = kid
	if got, _ := c.do(client(), "POST", "/api/login", map[string]string{"Username": "joe", "Password": "wrong-pass"}, nil); got != 401 {
		t.Error("wrong password", got)
	}
	// new tokens: 32 random bytes, base64url; device and assistant tokens carry hh_ (S-SESS-1, S-TOK-1)
	cl := client()
	c.do(cl, "POST", "/api/login", map[string]string{"Username": "joe", "Password": "old-pass"}, nil)
	u, _ := http.NewRequest("GET", c.srv.URL, nil)
	var sess string
	for _, ck := range cl.Jar.Cookies(u.URL) {
		if ck.Name == cookieName {
			sess = ck.Value
		}
	}
	if len(sess) != 43 || strings.ContainsAny(sess, "+/=") {
		t.Errorf("session token %q", sess)
	}
	_, d := c.do(cl, "POST", "/api/me/devices", map[string]string{"Label": "PC"}, nil)
	if tok, _ := d["token"].(string); !strings.HasPrefix(tok, "hh_") || len(tok) != 46 {
		t.Errorf("device token %q", tok)
	}
}

// S-CSRF-1, 2, 4, 6: same-origin HTML forms pass (also with Origin: null from a no-referrer page);
// cross-site ones fail.
func TestWriteCheck(t *testing.T) {
	c, _ := newTC(t)
	if got := c.claim(c.c); got != 200 {
		t.Fatal("claim", got)
	}
	host := strings.TrimPrefix(c.srv.URL, "http://")
	form := "application/x-www-form-urlencoded"
	for _, x := range []struct {
		name string
		hdr  map[string]string
		want int
	}{
		{"Origin null + same-origin form", map[string]string{"Origin": "null", "Sec-Fetch-Site": "same-origin", "Content-Type": form}, 200},
		{"matching Origin form", map[string]string{"Origin": "http://" + host, "Sec-Fetch-Site": "same-origin", "Content-Type": form}, 200},
		{"matching Origin, old browser", map[string]string{"Origin": "http://" + host, "Content-Type": form}, 200},
		{"script with X-AoN-Request", map[string]string{"X-AoN-Request": "1"}, 200},
		{"script with JSON", map[string]string{"Content-Type": "application/json"}, 200},
		{"script with X-HHub (older name)", map[string]string{"X-HHub": "1"}, 200},
		{"cross-site form", map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site", "Content-Type": form}, 403},
		{"same-site form", map[string]string{"Origin": "https://other.example", "Sec-Fetch-Site": "same-site", "Content-Type": form}, 403},
		{"sandboxed frame", map[string]string{"Origin": "null", "Sec-Fetch-Site": "cross-site", "Content-Type": form}, 403},
		{"Origin null over plain HTTP (no Sec-Fetch-Site)", map[string]string{"Origin": "null", "Content-Type": form}, 403},
		{"foreign Origin, old browser", map[string]string{"Origin": "https://evil.example", "Content-Type": form}, 403},
		{"foreign Origin with X-HHub", map[string]string{"Origin": "https://evil.example", "X-HHub": "1"}, 403},
		{"no headers at all", map[string]string{"Content-Type": form}, 403},
	} {
		// /api/ack-all style writes need a body; logout needs none, so it shows the check alone. Sign in again each time.
		cl := client()
		c.do(cl, "POST", "/api/login", map[string]string{"Username": "mom", "Password": testPW}, nil)
		if got := c.raw(cl, "POST", "/api/logout", "", x.hdr); got != x.want {
			t.Errorf("%s: %d, want %d", x.name, got, x.want)
		}
	}
	// a cross-site JSON write with the cookie is refused too; a bearer token skips the check (S-CSRF-3)
	if got, _ := c.do(c.c, "POST", "/api/accounts", map[string]any{"name": "x"}, map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}); got != 403 {
		t.Error("cross-site JSON write", got)
	}
	if got, _ := c.do(c.c, "POST", "/api/login", map[string]string{"Username": "mom", "Password": testPW}, map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}); got != 403 {
		t.Error("cross-site sign-in", got)
	}
}

// S-NET-4, S-SETUP-6: cloudflared on the same host connects from 127.0.0.1 with Cf-Connecting-IP; that is not
// local, so first login is refused (and the code stays valid).
func TestTunnelIsNotLocal(t *testing.T) {
	c, s := newTC(t)
	code := c.code
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:41000"
	if !c.sv.local(req) {
		t.Fatal("loopback without headers should be local")
	}
	for _, h := range []string{"Cf-Connecting-IP", "X-Forwarded-For", "X-Real-IP", "Forwarded", "True-Client-IP"} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = "172.17.0.1:41000"
		r.Header.Set(h, "203.0.113.9")
		if c.sv.local(r) {
			t.Errorf("%s from an untrusted peer counted as local", h)
		}
	}
	got, m := c.do(c.c, "POST", "/api/setup", map[string]string{"Password": testPW, "Password2": testPW, "Code": code}, map[string]string{"Cf-Connecting-IP": "203.0.113.9"})
	if got != 403 || s.UserCount() != 0 {
		t.Fatal("first login through a tunnel", got, m)
	}
	_, st := c.do(c.c, "GET", "/api/state", nil, map[string]string{"Cf-Connecting-IP": "203.0.113.9"})
	if st["setup_local"] != false {
		t.Error("state says local through a tunnel", st)
	}
	if c.code != code {
		t.Fatal("refused tunnel try changed the code")
	}
	// trusted proxy (TRUSTED_PROXIES env or setting): the real client decides; a LAN client is local
	c.sv.envProxies = "127.0.0.1"
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:41000"
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	if c.sv.local(r) || c.sv.clientIP(r) != "203.0.113.9" {
		t.Error("internet client behind a trusted proxy counted as local")
	}
	r.Header.Set("X-Forwarded-For", "192.168.1.21")
	if !c.sv.local(r) {
		t.Error("LAN client behind a trusted proxy not local")
	}
	c.sv.envProxies = ""
	if got := c.claim(c.c); got != 200 {
		t.Fatal("local claim", got)
	}
}

// S-RATE-1, 2: 10 failures per client and username in 15 minutes; a success clears the count.
func TestRateLimit(t *testing.T) {
	c, _ := newTC(t)
	c.claim(c.c)
	try := func(name, pw string) int {
		got, _ := c.do(client(), "POST", "/api/login", map[string]string{"Username": name, "Password": pw}, nil)
		return got
	}
	for i := 0; i < 9; i++ {
		try("mom", "nope-nope")
	}
	if got := try("mom", testPW); got != 200 {
		t.Fatal("ninth failure blocked the right password", got)
	}
	for i := 0; i < 10; i++ {
		if got := try("mom", "nope-nope"); got != 401 {
			t.Fatalf("failure %d after a success: %d", i+1, got)
		}
	}
	if got := try("mom", testPW); got != 429 {
		t.Error("eleventh try not blocked", got)
	}
	if got := try("MOM", testPW); got != 429 {
		t.Error("username case dodged the limit", got)
	}
	// an unknown user gets the same answer as a wrong password (S-RATE-3)
	_, m1 := c.do(client(), "POST", "/api/login", map[string]string{"Username": "nobody", "Password": "x"}, nil)
	_, m2 := c.do(client(), "POST", "/api/login", map[string]string{"Username": "dad", "Password": "x"}, nil)
	if m1["error"] != m2["error"] {
		t.Error("answers differ", m1, m2)
	}
	// wrong setup codes are limited too
	c2, _ := newTC(t)
	last := 0
	for i := 0; i < 11; i++ {
		last, _ = c2.do(client(), "POST", "/api/setup", map[string]string{"Password": testPW, "Password2": testPW, "Code": "wrong"}, nil)
	}
	if last != 429 {
		t.Error("setup codes not limited", last)
	}
}

// S-SETUP-7: reset-password clears the first account's password and sessions; the running server notices on
// the next request and logs a new code; the new code claims the same account.
func TestResetPassword(t *testing.T) {
	c, s := newTC(t)
	if got := c.claim(c.c); got != 200 {
		t.Fatal("claim", got)
	}
	old := c.code
	s.CreateUser("dad", "Dad", testPW, core.RoleAdult, "")
	mom, _ := s.Login("mom", testPW)
	s.DB.Exec(`UPDATE users SET totp_on=1, totp_secret='GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ' WHERE id=?`, mom.ID)
	// the server is claimed: health checks do not make codes
	c.do(c.c, "GET", "/api/ping", nil, nil)
	if c.code != old {
		t.Fatal("code made on a claimed install")
	}
	// a second admin: reset-password never touches it (only the first account can be claimed again)
	s.CreateUser("admin2", "Admin 2", testPW, core.RoleAdmin, "")
	before := passHash(s, "admin2")
	name, err := s.ResetPassword("mom") // what `hhub reset-password` runs, in its own process
	if err != nil || name != "mom" {
		t.Fatal(name, err)
	}
	if passHash(s, "admin2") != before || passHash(s, "dad") == "" {
		t.Error("reset-password changed another account")
	}
	// the Docker health check (or any page) makes and logs a new code
	c.do(client(), "GET", "/api/ping", nil, nil)
	if c.code == old || c.code == "" {
		t.Fatal("no new code after reset-password")
	}
	if got, _ := c.do(c.c, "GET", "/api/me", nil, nil); got != 401 {
		t.Error("old session survived reset-password", got)
	}
	if _, err := s.Login("mom", testPW); err == nil {
		t.Error("old password works after reset")
	}
	_, st := c.do(client(), "GET", "/api/state", nil, nil)
	if st["setup_needed"] != true || st["setup_reset"] != true || st["setup_username"] != "mom" {
		t.Fatal("state after reset", st)
	}
	if got, _ := c.do(client(), "POST", "/api/login", map[string]string{"Username": "dad", "Password": testPW}, nil); got != 200 {
		t.Error("other members cannot sign in while the admin is reset", got)
	}
	newPW := "a-new-password-2"
	cl := client()
	if got, _ := c.do(cl, "POST", "/api/setup", map[string]string{"Password": newPW, "Password2": newPW, "Code": c.code}, nil); got != 200 {
		t.Fatal("claim after reset", got)
	}
	u, err := s.Login("mom", newPW)
	if err != nil || u.ID != mom.ID || u.Role != core.RoleAdmin || s.UserCount() != 3 || s.TwoStepOn(u.ID) {
		t.Fatal("after reset", u, err)
	}
	if got, _ := c.do(cl, "GET", "/api/me", nil, nil); got != 200 {
		t.Error("claim did not sign in", got)
	}
}

// S-SESS-4: a password change ends the user's other browser sessions, keeps this one and the device tokens.
func TestPasswordChangeEndsOtherSessions(t *testing.T) {
	c, _ := newTC(t)
	c.claim(c.c)
	other := client()
	c.do(other, "POST", "/api/login", map[string]string{"Username": "mom", "Password": testPW}, nil)
	_, d := c.do(c.c, "POST", "/api/me/devices", map[string]string{"Label": "PC"}, nil)
	dev, _ := d["token"].(string)
	newPW := "another-pass-123"
	if got, m := c.do(c.c, "POST", "/api/me/password", map[string]string{"Current": testPW, "New": "too-short"}, nil); got != 400 {
		t.Fatal("short new password", got, m)
	}
	if got, m := c.do(c.c, "POST", "/api/me/password", map[string]string{"Current": testPW, "New": newPW}, nil); got != 200 {
		t.Fatal("change", got, m)
	}
	if got, _ := c.do(c.c, "GET", "/api/me", nil, nil); got != 200 {
		t.Error("this session ended", got)
	}
	if got, _ := c.do(other, "GET", "/api/me", nil, nil); got != 401 {
		t.Error("other session survived", got)
	}
	if got, _ := c.do(&http.Client{}, "GET", "/api/notifications", nil, bearerHdr(dev)); got != 200 {
		t.Error("device token ended", got)
	}
}

func body(t *testing.T, url string) string {
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}
