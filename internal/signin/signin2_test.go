// Vendored from aon082910/aon-signin go/signin, spec 2.0.1 (tag v2.0.1, commit 9910205).
// Do not edit here: fix it in aon-signin and copy it again together with testdata/cases.json.

package signin

// Tests for the 2.0 sections of cases.json (OIDC, TOTP, second step, bounded verify, IsMachine).

import (
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"hash"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type step2 struct {
	Op, User, Token, Fn, Want, State, Binding, Code, Error string
	Seconds                                                int64
	URLPrefix                                              string            `json:"url_prefix"`
	Params                                                 map[string]string `json:"params"`
}

type cases2 struct {
	TOTPRFC []struct {
		Time     int64
		Alg      string
		KeyASCII string `json:"key_ascii"`
		Digits   int
		Code     string
	} `json:"totp_rfc6238"`
	TOTPVerify []struct {
		Name, Secret, Code string
		Now                int64
		LastStep           int64 `json:"last_step"`
		OK                 bool  `json:"ok"`
		Step               int64
	} `json:"totp_verify"`
	TOTPURI    []struct{ Issuer, Account, Secret, URI string } `json:"totp_uri"`
	BackupCode []struct {
		Name, Input, Hash string
		Hashes, Left      []string
		OK                bool `json:"ok"`
	} `json:"backup_code"`
	SecondStep []struct {
		Name  string
		Steps []step2
	} `json:"second_step"`
	PKCE     []struct{ Verifier, Challenge string } `json:"pkce"`
	OIDCFlow []struct {
		Name   string
		Config struct {
			Issuer                string
			ClientID              string `json:"client_id"`
			RedirectURL           string `json:"redirect_url"`
			AuthorizationEndpoint string `json:"authorization_endpoint"`
			Scopes                []string
		}
		Steps []step2
	} `json:"oidc_flow"`
	IDToken []struct {
		Name, Issuer, Nonce, Token, Sub, Error string
		ClientID                               string `json:"client_id"`
		Now                                    int64
		Claims, Header                         map[string]any
		OK                                     bool `json:"ok"`
	} `json:"id_token"`
	Endpoint []struct {
		URL string
		OK  bool `json:"ok"`
	} `json:"oidc_endpoint"`
	Discovery []struct {
		Name, Issuer string
		Doc          map[string]any
		OK           bool `json:"ok"`
	} `json:"oidc_discovery"`
	SubjectKey []struct{ Issuer, Sub, Key string } `json:"subject_key"`
	Bounded    []struct {
		Name, Password, Hash string
		Max                  struct{ Memory, Time, Threads uint32 }
		OK                   bool `json:"ok"`
	} `json:"hash_verify_bounded"`
	Machine []struct {
		Name, Peer string
		Headers    map[string]string
		Machine    bool
	} `json:"machine"`
}

func load2(t *testing.T) cases2 {
	t.Helper()
	b, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		b, err = os.ReadFile("../../conformance/cases.json")
	}
	if err != nil {
		t.Fatal(err)
	}
	var c cases2
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	// A missing section must fail, never pass with zero cases (a cases.json older than 2.0).
	if len(c.TOTPRFC) == 0 || len(c.TOTPVerify) == 0 || len(c.TOTPURI) == 0 || len(c.BackupCode) == 0 ||
		len(c.SecondStep) == 0 || len(c.PKCE) == 0 || len(c.OIDCFlow) == 0 || len(c.IDToken) == 0 ||
		len(c.Endpoint) == 0 || len(c.Discovery) == 0 || len(c.SubjectKey) == 0 || len(c.Bounded) == 0 || len(c.Machine) == 0 {
		t.Fatal("cases.json is missing a 2.0 section")
	}
	return c
}

func TestConformanceTOTPRFC6238(t *testing.T) {
	algs := map[string]func() hash.Hash{"SHA1": sha1.New, "SHA256": sha256.New, "SHA512": sha512.New}
	for _, c := range load2(t).TOTPRFC {
		got := hotp([]byte(c.KeyASCII), uint64(c.Time/TOTPPeriod), c.Digits, algs[c.Alg])
		if got != c.Code {
			t.Errorf("RFC 6238 %s at %d: %s want %s", c.Alg, c.Time, got, c.Code)
		}
	}
}

func TestConformanceTOTPVerify(t *testing.T) {
	for _, c := range load2(t).TOTPVerify {
		step, ok := TOTPVerify(c.Secret, c.Code, c.LastStep, time.Unix(c.Now, 0))
		if ok != c.OK || (ok && step != c.Step) {
			t.Errorf("%s: got (%d,%v) want (%d,%v)", c.Name, step, ok, c.Step, c.OK)
		}
	}
}

func TestConformanceTOTPURI(t *testing.T) {
	for _, c := range load2(t).TOTPURI {
		if got := TOTPURI(c.Issuer, c.Account, c.Secret); got != c.URI {
			t.Errorf("TOTPURI(%q,%q)=%s want %s", c.Issuer, c.Account, got, c.URI)
		}
	}
}

func TestConformanceBackupCode(t *testing.T) {
	for _, c := range load2(t).BackupCode {
		if c.Hash != "" {
			if got := HashBackupCode(c.Input); got != c.Hash {
				t.Errorf("%s: hash %s want %s", c.Name, got, c.Hash)
			}
			continue
		}
		rest, ok := UseBackupCode(c.Input, c.Hashes)
		if ok != c.OK || strings.Join(rest, ",") != strings.Join(c.Left, ",") {
			t.Errorf("%s: got (%v,%v) want (%v,%v)", c.Name, rest, ok, c.Left, c.OK)
		}
	}
}

func TestConformanceSecondStep(t *testing.T) {
	errFn := errors.New("check failed")
	for _, c := range load2(t).SecondStep {
		now := time.Unix(1800000000, 0)
		s := &SecondStep{Now: func() time.Time { return now }}
		var tokens []string
		for i, st := range c.Steps {
			tok := "unknown-token"
			switch st.Token {
			case "last":
				tok = tokens[len(tokens)-1]
			case "first":
				tok = tokens[0]
			}
			switch st.Op {
			case "begin":
				x, err := s.Begin(st.User)
				if err != nil {
					t.Fatal(err)
				}
				tokens = append(tokens, x)
			case "advance":
				now = now.Add(time.Duration(st.Seconds) * time.Second)
			case "peek":
				if u, _ := s.Peek(tokens[len(tokens)-1]); u != st.User {
					t.Errorf("%s step %d: peek %q want %q", c.Name, i, u, st.User)
				}
			case "check":
				user, ok, err := s.Check(tok, func(string) (bool, error) {
					switch st.Fn {
					case "ok":
						return true, nil
					case "error":
						return false, errFn
					}
					return false, nil
				})
				got := "wrong"
				switch {
				case ok:
					got = "ok"
				case errors.Is(err, ErrStepEnded):
					got = "ended"
				case errors.Is(err, errFn):
					got = "error"
				case err != nil:
					got = err.Error()
				}
				if got != st.Want {
					t.Errorf("%s step %d: got %s want %s", c.Name, i, got, st.Want)
				}
				if st.User != "" && user != st.User {
					t.Errorf("%s step %d: user %q want %q", c.Name, i, user, st.User)
				}
			default:
				t.Fatalf("unknown op %q", st.Op)
			}
		}
	}
}

func TestConformancePKCE(t *testing.T) {
	for _, c := range load2(t).PKCE {
		if got := PKCEChallenge(c.Verifier); got != c.Challenge {
			t.Errorf("PKCEChallenge=%s want %s", got, c.Challenge)
		}
	}
}

func oidcKind(err error) string {
	var e *OIDCError
	if errors.As(err, &e) {
		return e.Kind
	}
	if err == nil {
		return "ok"
	}
	return err.Error()
}

func TestConformanceOIDCFlow(t *testing.T) {
	for _, c := range load2(t).OIDCFlow {
		now := time.Unix(1800000000, 0)
		o := &OIDC{Issuer: c.Config.Issuer, ClientID: c.Config.ClientID, RedirectURL: c.Config.RedirectURL,
			AuthorizationEndpoint: c.Config.AuthorizationEndpoint, Scopes: c.Config.Scopes, Now: func() time.Time { return now }}
		var starts []OIDCStart
		var states, challenges []string
		for i, st := range c.Steps {
			switch st.Op {
			case "advance":
				now = now.Add(time.Duration(st.Seconds) * time.Second)
			case "start":
				s, err := o.Start()
				if got := oidcKind(err); got != st.Want {
					t.Errorf("%s step %d: start %s want %s", c.Name, i, got, st.Want)
					continue
				}
				if err != nil {
					continue
				}
				if st.URLPrefix != "" && !strings.HasPrefix(s.URL, st.URLPrefix) {
					t.Errorf("%s: URL %s does not start with %s", c.Name, s.URL, st.URLPrefix)
				}
				u, _ := url.Parse(s.URL)
				q := u.Query()
				for k, v := range st.Params {
					if q.Get(k) != v {
						t.Errorf("%s: param %s=%q want %q", c.Name, k, q.Get(k), v)
					}
				}
				if len(q.Get("state")) < 22 || len(q.Get("nonce")) < 22 || q.Get("code_challenge") == "" || len(s.Binding) < 43 {
					t.Errorf("%s: state, nonce, challenge or binding too short: %s", c.Name, s.URL)
				}
				starts = append(starts, s)
				states = append(states, q.Get("state"))
				challenges = append(challenges, q.Get("code_challenge"))
			case "callback":
				pick := func(which string, list []string, other string) string {
					switch which {
					case "last":
						return list[len(list)-1]
					case "first":
						return list[0]
					case "none":
						return ""
					}
					return other
				}
				var bindings []string
				for _, s := range starts {
					bindings = append(bindings, s.Binding)
				}
				q := url.Values{}
				if s := pick(st.State, states, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"); s != "" {
					q.Set("state", s)
				}
				if st.Code != "" {
					q.Set("code", st.Code)
				}
				if st.Error != "" {
					q.Set("error", st.Error)
				}
				cb, err := o.Callback(q, pick(st.Binding, bindings, NewToken("")))
				if got := oidcKind(err); got != st.Want {
					t.Errorf("%s step %d: callback %s want %s", c.Name, i, got, st.Want)
					continue
				}
				if err != nil {
					continue
				}
				idx := len(states) - 1
				if st.State == "first" {
					idx = 0
				}
				if PKCEChallenge(cb.Verifier) != challenges[idx] || cb.Code != st.Code || cb.RedirectURL != c.Config.RedirectURL || cb.Nonce == "" {
					t.Errorf("%s step %d: callback result does not match the start", c.Name, i)
				}
				f := o.TokenForm(cb)
				if f.Get("grant_type") != "authorization_code" || f.Get("code") != st.Code || f.Get("redirect_uri") != c.Config.RedirectURL ||
					f.Get("client_id") != c.Config.ClientID || f.Get("code_verifier") != cb.Verifier {
					t.Errorf("%s: token form %v", c.Name, f)
				}
			default:
				t.Fatalf("unknown op %q", st.Op)
			}
		}
	}
}

func jwtPart(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

func TestConformanceIDToken(t *testing.T) {
	for _, c := range load2(t).IDToken {
		tok := c.Token
		if c.Claims != nil {
			h := c.Header
			if h == nil {
				h = map[string]any{"alg": "RS256", "kid": "main", "typ": "JWT"}
			}
			tok = jwtPart(h) + "." + jwtPart(c.Claims) + ".c2ln"
		}
		claims, err := CheckIDToken(tok, c.Issuer, c.ClientID, c.Nonce, time.Unix(c.Now, 0))
		if c.OK {
			if err != nil || claims.Subject != c.Sub {
				t.Errorf("%s: %v (sub %q)", c.Name, err, claims.Subject)
			}
			continue
		}
		if got := oidcKind(err); got != c.Error {
			t.Errorf("%s: error %s want %s", c.Name, got, c.Error)
		}
	}
}

func TestConformanceOIDCEndpointDiscoveryKey(t *testing.T) {
	c := load2(t)
	for _, e := range c.Endpoint {
		if got := CheckEndpoint(e.URL) == nil; got != e.OK {
			t.Errorf("CheckEndpoint(%q)=%v want %v", e.URL, got, e.OK)
		}
	}
	for _, d := range c.Discovery {
		if got := CheckDiscovery(d.Issuer, d.Doc) == nil; got != d.OK {
			t.Errorf("discovery %s: %v want %v", d.Name, got, d.OK)
		}
	}
	for _, k := range c.SubjectKey {
		if got := SubjectKey(k.Issuer, k.Sub); got != k.Key {
			t.Errorf("SubjectKey=%s want %s", got, k.Key)
		}
	}
}

func TestConformanceHashVerifyBounded(t *testing.T) {
	for _, c := range load2(t).Bounded {
		ok, _ := VerifyBounded(c.Password, c.Hash, ArgonCost{c.Max.Memory, c.Max.Time, c.Max.Threads})
		if ok != c.OK {
			t.Errorf("%s: ok=%v want %v", c.Name, ok, c.OK)
		}
	}
}

func TestConformanceMachine(t *testing.T) {
	for _, c := range load2(t).Machine {
		h := http.Header{}
		for k, v := range c.Headers {
			h.Set(k, v)
		}
		addr := c.Peer + ":1234"
		if strings.Contains(c.Peer, ":") {
			addr = "[" + c.Peer + "]:1234"
		}
		if got := IsMachine(addr, h); got != c.Machine {
			t.Errorf("%s: %v want %v", c.Name, got, c.Machine)
		}
	}
}

// Unit tests that the shared cases cannot express.

func TestTOTPRoundTrip(t *testing.T) {
	s := NewTOTPSecret()
	if len(s) != 32 {
		t.Fatalf("secret %q", s)
	}
	now := time.Now()
	step, ok := TOTPVerify(s, TOTPCode(s, now), 0, now)
	if !ok || step != TOTPStep(now) {
		t.Fatal("own code refused")
	}
	if _, ok := TOTPVerify(s, TOTPCode(s, now), step, now); ok {
		t.Fatal("replay accepted")
	}
	if NewTOTPSecret() == s {
		t.Fatal("secret not random")
	}
}

func TestNewBackupCodes(t *testing.T) {
	codes, hashes := NewBackupCodes()
	if len(codes) != BackupCodeCount || len(hashes) != BackupCodeCount {
		t.Fatal("count")
	}
	seen := map[string]bool{}
	for i, c := range codes {
		if len(c) != 19 || seen[c] || HashBackupCode(c) != hashes[i] {
			t.Fatalf("code %d: %q", i, c)
		}
		seen[c] = true
	}
	rest, ok := UseBackupCode(strings.ToLower(codes[3]), hashes)
	if !ok || len(rest) != BackupCodeCount-1 || len(hashes) != BackupCodeCount {
		t.Fatal("use did not remove exactly one, or changed the input")
	}
	if _, ok := UseBackupCode(codes[3], rest); ok {
		t.Fatal("backup code used twice")
	}
}

func TestSecondStepBusyAndFull(t *testing.T) {
	s := &SecondStep{Max: 2}
	tok, _ := s.Begin("aon0829")
	inside, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.Check(tok, func(string) (bool, error) { close(inside); <-release; return false, nil })
	}()
	<-inside
	if _, ok, err := s.Check(tok, func(string) (bool, error) { return true, nil }); ok || !errors.Is(err, ErrStepBusy) {
		t.Fatalf("second check during the first: ok=%v err=%v", ok, err)
	}
	close(release)
	wg.Wait()
	if _, ok, err := s.Check(tok, func(string) (bool, error) { return true, nil }); !ok || err != nil {
		t.Fatalf("busy check counted or ended the step: %v", err)
	}
	s.Begin("a")
	s.Begin("b")
	if _, err := s.Begin("c"); !errors.Is(err, ErrPendingFull) {
		t.Fatal("cap not enforced")
	}
}

func TestOIDCPendingCap(t *testing.T) {
	o := &OIDC{Issuer: "https://idp.example", ClientID: "c", RedirectURL: "https://app.example/cb",
		AuthorizationEndpoint: "https://idp.example/auth", Max: 2}
	for i := 0; i < 2; i++ {
		if _, err := o.Start(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := o.Start(); oidcKind(err) != "full" {
		t.Fatalf("cap: %v", err)
	}
}

func TestCheckIDTokenMethod(t *testing.T) {
	o := &OIDC{Issuer: "https://idp.example/", ClientID: "c", Now: func() time.Time { return time.Unix(1000, 0) }}
	tok := jwtPart(map[string]any{"alg": "RS256"}) + "." + jwtPart(map[string]any{"iss": "https://idp.example", "aud": "c",
		"sub": "s1", "exp": 2000, "iat": 990, "nonce": "n1"}) + ".x"
	cl, err := o.CheckIDToken(tok, OIDCCallback{Nonce: "n1"})
	if err != nil || cl.Key() != "https://idp.example|s1" {
		t.Fatalf("%v %q", err, cl.Key())
	}
}

// 2.0.1 sections: id_token_from and oidc_link.

type cases201 struct {
	IDTokenFrom []struct {
		Name    string
		Answer  map[string]any
		OK      bool   `json:"ok"`
		IDToken string `json:"id_token"`
	} `json:"id_token_from"`
	OIDCLink []struct {
		Name   string
		Config struct {
			Issuer                string
			ClientID              string `json:"client_id"`
			RedirectURL           string `json:"redirect_url"`
			AuthorizationEndpoint string `json:"authorization_endpoint"`
		}
		Steps []struct {
			Op, Account, Want, State, Binding, Code string
			Seconds                                 int64
			Link                                    *string
		}
	} `json:"oidc_link"`
	SSOSecondStep []struct {
		Name              string
		Admin             bool `json:"admin"`
		ProviderTwoFactor bool `json:"provider_two_factor"`
		SecondStep        bool `json:"second_step"`
	} `json:"sso_second_step"`
}

func load201(t *testing.T) cases201 {
	t.Helper()
	b, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		b, err = os.ReadFile("../../conformance/cases.json")
	}
	if err != nil {
		t.Fatal(err)
	}
	var c cases201
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.IDTokenFrom) == 0 || len(c.OIDCLink) == 0 || len(c.SSOSecondStep) == 0 {
		t.Fatal("cases.json is missing a 2.0.1 section")
	}
	return c
}

func TestConformanceIDTokenFrom(t *testing.T) {
	for _, c := range load201(t).IDTokenFrom {
		got, err := IDTokenFrom(c.Answer)
		if c.OK {
			if err != nil || got != c.IDToken {
				t.Errorf("%s: %q %v", c.Name, got, err)
			}
			continue
		}
		if oidcKind(err) != "id_token" || got != "" {
			t.Errorf("%s: %q %v, want kind id_token", c.Name, got, err)
		}
	}
}

func TestConformanceSSOSecondStep(t *testing.T) {
	for _, c := range load201(t).SSOSecondStep {
		if got := SSONeedsSecondStep(c.Admin, c.ProviderTwoFactor); got != c.SecondStep {
			t.Errorf("%s: %v want %v", c.Name, got, c.SecondStep)
		}
	}
}

func TestConformanceOIDCLink(t *testing.T) {
	for _, c := range load201(t).OIDCLink {
		now := time.Unix(1800000000, 0)
		o := &OIDC{Issuer: c.Config.Issuer, ClientID: c.Config.ClientID, RedirectURL: c.Config.RedirectURL,
			AuthorizationEndpoint: c.Config.AuthorizationEndpoint, Now: func() time.Time { return now }}
		var states, bindings []string
		pick := func(which string, list []string) string {
			switch which {
			case "last":
				return list[len(list)-1]
			case "first":
				return list[0]
			case "none":
				return ""
			}
			return NewToken("")
		}
		for i, st := range c.Steps {
			switch st.Op {
			case "advance":
				now = now.Add(time.Duration(st.Seconds) * time.Second)
			case "start", "start_link":
				var s OIDCStart
				var err error
				if st.Op == "start" {
					s, err = o.Start()
				} else {
					s, err = o.StartLink(st.Account)
				}
				if got := oidcKind(err); got != st.Want {
					t.Errorf("%s step %d: %s %s want %s", c.Name, i, st.Op, got, st.Want)
					continue
				}
				if err != nil {
					continue
				}
				u, _ := url.Parse(s.URL)
				if u.Query().Get("code_challenge_method") != "S256" || u.Query().Get("nonce") == "" {
					t.Errorf("%s: link start is not a full sign-in start: %s", c.Name, s.URL)
				}
				states = append(states, u.Query().Get("state"))
				bindings = append(bindings, s.Binding)
			case "callback":
				q := url.Values{}
				q.Set("state", pick(st.State, states))
				q.Set("code", st.Code)
				cb, err := o.Callback(q, pick(st.Binding, bindings))
				if got := oidcKind(err); got != st.Want {
					t.Errorf("%s step %d: callback %s want %s", c.Name, i, got, st.Want)
					continue
				}
				if err == nil && st.Link != nil && cb.Link != *st.Link {
					t.Errorf("%s step %d: link %q want %q", c.Name, i, cb.Link, *st.Link)
				}
			default:
				t.Fatalf("unknown op %q", st.Op)
			}
		}
	}
}
