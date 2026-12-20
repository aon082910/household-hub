// Vendored from aon082910/aon-signin go/signin, spec 2.0.1 (tag v2.0.1, commit 9910205).
// Do not edit here: fix it in aon-signin and copy it again together with testdata/cases.json.

package signin

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

type cases struct {
	HashVerify []struct {
		Rule, Password, Hash string
		OK                   bool  `json:"ok"`
		NeedsRehash          *bool `json:"needs_rehash"`
	} `json:"hash_verify"`
	PasswordPolicy []struct {
		Rule           string
		Password       string
		PasswordRepeat []any `json:"password_repeat"`
		OK             bool  `json:"ok"`
	} `json:"password_policy"`
	SetupCodeNormalize []struct{ Rule, In, Out string } `json:"setup_code_normalize"`
	Client             []struct {
		Rule, Name, Peer, Client string
		Headers                  map[string]string
		Trusted                  []string
		Local                    bool
	} `json:"client"`
	Origin []struct {
		Rule, Method, Origin, Host string
		ForwardedHost              string `json:"forwarded_host"`
		PeerTrusted                bool   `json:"peer_trusted"`
		Allowed                    []string
		OK                         bool `json:"ok"`
	} `json:"origin"`
	Write []struct {
		Rule, Name, Method, Host, Origin string
		SecFetchSite                     string `json:"sec_fetch_site"`
		ContentType                      string `json:"content_type"`
		XAoNRequest                      string `json:"x_aon_request"`
		ForwardedHost                    string `json:"forwarded_host"`
		PeerTrusted                      bool   `json:"peer_trusted"`
		Allowed                          []string
		ScriptHeaders                    []string          `json:"extra_headers"`
		Extra                            map[string]string `json:"extra"`
		OK                               bool              `json:"ok"`
	} `json:"write"`
	Setup []struct {
		Rule, Name string
		Start      bool
		Steps      []struct {
			Op, Code, Fn, Want string
			Active             *bool
			Announced          *int
		}
	} `json:"setup"`
}

func load(t *testing.T) cases {
	t.Helper()
	// In this repo the cases live in conformance/. In an app's vendored copy, put cases.json in testdata/.
	b, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		b, err = os.ReadFile("../../conformance/cases.json")
	}
	if err != nil {
		t.Fatal(err)
	}
	var c cases
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	// A missing section must fail, never pass with zero cases.
	if len(c.HashVerify) == 0 || len(c.PasswordPolicy) == 0 || len(c.SetupCodeNormalize) == 0 || len(c.Client) == 0 ||
		len(c.Origin) == 0 || len(c.Write) == 0 || len(c.Setup) == 0 {
		t.Fatal("cases.json is missing a section")
	}
	return c
}

func TestConformanceHashVerify(t *testing.T) {
	for i, c := range load(t).HashVerify {
		ok, rehash := Verify(c.Password, c.Hash)
		if ok != c.OK {
			t.Errorf("case %d (%s, %.20s): ok=%v want %v", i, c.Rule, c.Hash, ok, c.OK)
		}
		if c.NeedsRehash != nil && ok && rehash != *c.NeedsRehash {
			t.Errorf("case %d (%s, %.20s): needsRehash=%v want %v", i, c.Rule, c.Hash, rehash, *c.NeedsRehash)
		}
	}
}

func TestConformancePolicy(t *testing.T) {
	for i, c := range load(t).PasswordPolicy {
		pw := c.Password
		if len(c.PasswordRepeat) == 2 {
			pw = strings.Repeat(c.PasswordRepeat[0].(string), int(c.PasswordRepeat[1].(float64)))
		}
		if got := CheckPolicy(pw) == nil; got != c.OK {
			t.Errorf("case %d (%d bytes): ok=%v want %v", i, len(pw), got, c.OK)
		}
	}
}

func TestConformanceSetupNormalize(t *testing.T) {
	for _, c := range load(t).SetupCodeNormalize {
		if got := NormalizeCode(c.In); got != c.Out {
			t.Errorf("NormalizeCode(%q)=%q want %q", c.In, got, c.Out)
		}
	}
}

func TestConformanceClient(t *testing.T) {
	for _, c := range load(t).Client {
		p, bad := ParseProxies(strings.Join(c.Trusted, ","))
		if len(bad) > 0 {
			t.Fatalf("%s: bad proxies %v", c.Name, bad)
		}
		h := http.Header{}
		for k, v := range c.Headers {
			h.Set(k, v)
		}
		client, local := p.Client(c.Peer+":12345", h)
		if strings.Contains(c.Peer, ":") { // IPv6 needs brackets in host:port
			client, local = p.Client("["+c.Peer+"]:12345", h)
		}
		if c.Peer == "not-an-ip" {
			client, local = p.Client(c.Peer, h)
		}
		if client != c.Client || local != c.Local {
			t.Errorf("%s: got (%s,%v) want (%s,%v)", c.Name, client, local, c.Client, c.Local)
		}
	}
}

func TestConformanceOrigin(t *testing.T) {
	for i, c := range load(t).Origin {
		r := httptest.NewRequest(c.Method, "http://"+c.Host+"/x", nil)
		r.Host = c.Host
		r.RemoteAddr = "203.0.113.50:5555"
		var p Proxies
		if c.PeerTrusted {
			r.RemoteAddr = "172.18.0.2:5555"
			p, _ = ParseProxies("172.18.0.2")
		}
		if c.Origin != "" {
			r.Header.Set("Origin", c.Origin)
		}
		if c.ForwardedHost != "" {
			r.Header.Set("X-Forwarded-Host", c.ForwardedHost)
		}
		if got := p.CheckOrigin(r, c.Allowed); got != c.OK {
			t.Errorf("case %d (%s %s from %s): ok=%v want %v", i, c.Method, c.Host, c.Origin, got, c.OK)
		}
	}
}

func TestConformanceWrite(t *testing.T) {
	for _, c := range load(t).Write {
		r := httptest.NewRequest(c.Method, "http://"+c.Host+"/x", nil)
		r.Host = c.Host
		r.RemoteAddr = "203.0.113.50:5555"
		var p Proxies
		if c.PeerTrusted {
			r.RemoteAddr = "172.18.0.2:5555"
			p, _ = ParseProxies("172.18.0.2")
		}
		for k, v := range map[string]string{"Origin": c.Origin, "Sec-Fetch-Site": c.SecFetchSite, "Content-Type": c.ContentType,
			"X-AoN-Request": c.XAoNRequest, "X-Forwarded-Host": c.ForwardedHost} {
			if v != "" {
				r.Header.Set(k, v)
			}
		}
		for k, v := range c.Extra {
			r.Header.Set(k, v)
		}
		if got := p.CheckWrite(r, c.Allowed, c.ScriptHeaders...); got != c.OK {
			t.Errorf("%s (%s): ok=%v want %v", c.Name, c.Rule, got, c.OK)
		}
		// SPEC section 6: what CheckWrite passes, Go's CrossOriginProtection (given the same allowed
		// origins) passes too, except an X-Forwarded-Host match from a trusted proxy without Sec-Fetch-Site.
		cop := http.NewCrossOriginProtection()
		for _, a := range c.Allowed {
			if err := cop.AddTrustedOrigin(a); err != nil {
				t.Fatal(err)
			}
		}
		xfhOnly := c.PeerTrusted && c.SecFetchSite == ""
		if c.OK && !xfhOnly && cop.Check(r) != nil {
			t.Errorf("%s: CheckWrite passes but Go's CrossOriginProtection refuses", c.Name)
		}
	}
}

func TestConformanceSetup(t *testing.T) {
	errFn := errors.New("fn failed")
	for _, c := range load(t).Setup {
		var shown []string
		s := &SetupCode{Announce: func(d string) { shown = append(shown, d) }}
		if c.Start {
			s.Ensure()
		}
		for i, st := range c.Steps {
			input := "0000-0000-0000-0000"
			switch st.Code {
			case "last", "last_lower", "first":
				if len(shown) == 0 {
					t.Fatalf("%s step %d: no code announced", c.Name, i)
				}
				input = shown[len(shown)-1]
				if st.Code == "first" {
					input = shown[0]
				} else if st.Code == "last_lower" {
					input = strings.ToLower(input)
				}
			}
			got := ""
			switch st.Op {
			case "ensure":
				s.Ensure()
			case "check":
				got = map[bool]string{true: "ok", false: "wrong"}[s.Check(input)]
			case "use":
				ok, err := s.Use(input, func() error {
					if st.Fn == "error" {
						return errFn
					}
					return nil
				})
				switch {
				case ok:
					got = "ok"
				case err == nil:
					got = "wrong"
				case errors.Is(err, errFn):
					got = "error"
				default:
					got = err.Error()
				}
			default:
				t.Fatalf("unknown op %q", st.Op)
			}
			if st.Want != "" && got != st.Want {
				t.Errorf("%s step %d (%s %s): got %s want %s", c.Name, i, st.Op, st.Code, got, st.Want)
			}
			if st.Active != nil && s.Active() != *st.Active {
				t.Errorf("%s step %d: active=%v want %v", c.Name, i, s.Active(), *st.Active)
			}
			if st.Announced != nil && len(shown) != *st.Announced {
				t.Errorf("%s step %d: announced %d want %d", c.Name, i, len(shown), *st.Announced)
			}
		}
	}
}

func TestSetupUseBusyAndPanic(t *testing.T) {
	var shown []string
	s := NewSetupCode(func(d string) { shown = append(shown, d) })
	code := shown[0]
	inside := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error)
	go func() {
		_, err := s.Use(code, func() error {
			close(inside)
			<-release
			return errors.New("save failed")
		})
		done <- err
	}()
	<-inside
	if !s.Active() {
		t.Fatal("reserved code reported as not active")
	}
	if ok, err := s.Use(code, nil); ok || !errors.Is(err, ErrSetupBusy) {
		t.Fatalf("second claim during the first: ok=%v err=%v", ok, err)
	}
	if s.Check(code) {
		t.Fatal("Check accepted a reserved code")
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("fn error lost")
	}
	func() {
		defer func() { _ = recover() }()
		s.Use(code, func() error { panic("boom") })
	}()
	if ok, err := s.Use(code, nil); !ok || err != nil {
		t.Fatalf("code lost after fn error and panic: ok=%v err=%v", ok, err)
	}
	if len(shown) != 1 {
		t.Fatalf("busy or failed claims counted as wrong tries: %v", shown)
	}
}

func TestHashRoundTrip(t *testing.T) {
	h, err := Hash("a long enough password")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("format: %s", h)
	}
	if ok, rehash := Verify("a long enough password", h); !ok || rehash {
		t.Fatalf("ok=%v rehash=%v", ok, rehash)
	}
	if ok, _ := Verify("a long enough passwore", h); ok {
		t.Fatal("wrong password accepted")
	}
	h2, _ := Hash("a long enough password")
	if h == h2 {
		t.Fatal("salt not random")
	}
	VerifyDummy("x") // must not panic
}

func TestSetupCode(t *testing.T) {
	var shown []string
	s := NewSetupCode(func(d string) { shown = append(shown, d) })
	if len(shown) != 1 || len(shown[0]) != 19 || strings.Count(shown[0], "-") != 3 {
		t.Fatalf("announce: %v", shown)
	}
	for _, ch := range strings.ReplaceAll(shown[0], "-", "") {
		if !strings.ContainsRune(crockford, ch) {
			t.Fatalf("bad char %q", ch)
		}
	}
	for i := 0; i < MaxSetupTries-1; i++ {
		if s.Check("0000-0000-0000-000X") {
			t.Fatal("wrong code accepted")
		}
	}
	if len(shown) != 1 {
		t.Fatal("renewed too early")
	}
	if !s.Check(strings.ToLower(shown[0])) {
		t.Fatal("right code (lower case) refused")
	}
	if s.Active() || s.Check(shown[0]) {
		t.Fatal("code reused")
	}
	s2 := NewSetupCode(func(d string) { shown = append(shown, d) })
	first := shown[len(shown)-1]
	for i := 0; i < MaxSetupTries; i++ {
		s2.Check("nope")
	}
	if len(shown) < 3 || shown[len(shown)-1] == first {
		t.Fatal("code not renewed after max tries")
	}
	if s2.Check(first) {
		t.Fatal("old code still works after renewal")
	}
}

func TestTokens(t *testing.T) {
	a, b := NewToken(""), NewToken("hh_")
	if len(a) != 43 || !strings.HasPrefix(b, "hh_") || a == b[3:] {
		t.Fatalf("tokens: %q %q", a, b)
	}
	if len(HashToken(a)) != 64 || HashToken(a) == a {
		t.Fatal("hash")
	}
	c := SessionCookie("s", a, true, time.Hour)
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 3600 || c.Path != "/" {
		t.Fatalf("cookie %+v", c)
	}
	if d := SessionCookie("s", a, false, 0); d.MaxAge != -1 || d.Value != "" {
		t.Fatalf("delete cookie %+v", d)
	}
}

func TestCheckWriteFormsAndScripts(t *testing.T) {
	var p Proxies
	r := httptest.NewRequest("POST", "http://app.local/x", strings.NewReader("a=1"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if p.CheckWrite(r, nil) {
		t.Fatal("form post without Origin or Sec-Fetch-Site accepted")
	}
	r.Header.Set("Origin", "http://app.local")
	if !p.CheckWrite(r, nil) {
		t.Fatal("same-origin form refused")
	}
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if p.CheckWrite(r, nil) {
		t.Fatal("cross-site form accepted")
	}
	j := httptest.NewRequest("POST", "http://app.local/x", nil)
	j.Header.Set("Content-Type", "application/json; charset=utf-8")
	if !p.CheckWrite(j, nil) {
		t.Fatal("json refused")
	}
	// Same verdict as Go's own CrossOriginProtection on a cross-site request.
	if http.NewCrossOriginProtection().Check(r) == nil {
		t.Fatal("Go's CrossOriginProtection accepted a request CheckWrite refuses")
	}
}

func TestHTTPSAndProxyUser(t *testing.T) {
	p, _ := ParseProxies("10.0.0.2")
	r := httptest.NewRequest("GET", "http://app/", nil)
	r.RemoteAddr = "10.0.0.9:1"
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("Remote-User", "aon0829")
	if p.IsHTTPS(r) || p.ProxyUser(r, "Remote-User") != "" {
		t.Fatal("untrusted peer believed")
	}
	r.RemoteAddr = "10.0.0.2:1"
	if !p.IsHTTPS(r) || p.ProxyUser(r, "Remote-User") != "aon0829" {
		t.Fatal("trusted peer ignored")
	}
	if p.ProxyUser(r, "") != "" {
		t.Fatal("proxy mode on without header setting")
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(0, 0)
	l := &Limiter{Max: 3, Window: time.Minute, Now: func() time.Time { return now }}
	k := LimitKey("1.2.3.4", "AON0829")
	if k != LimitKey("1.2.3.4", "aon0829") {
		t.Fatal("key not case-insensitive")
	}
	for i := 0; i < 3; i++ {
		if l.Blocked(k) {
			t.Fatal("blocked early")
		}
		l.Fail(k)
	}
	if !l.Blocked(k) {
		t.Fatal("not blocked")
	}
	now = now.Add(61 * time.Second)
	if l.Blocked(k) {
		t.Fatal("window did not end")
	}
	l.Fail(k)
	l.Success(k)
	if l.Blocked(k) {
		t.Fatal("success did not clear")
	}
}
