// Vendored from aon082910/aon-signin go/signin at commit b038548 (AoN Sign-In Spec 2.1.0).
// Do not edit here: fix aon-signin, then copy the files again.

package signin

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 2.1 sections: limiter, seal, sso_config, sso_client.

type limitStep struct {
	Op, Client, Name, Prefix string
	Times, Count             int
	Seconds                  int64
	Want                     bool
	Steps                    []limitStep
}

type ssoHTTP struct {
	Method, URL string
	Form        map[string]string
	Status      int
	Location    string
	JSON        json.RawMessage `json:"json"`
	Text        *string
	Claims      map[string]any
	Fail        bool
}

type cases21 struct {
	Limiter []struct {
		Name         string
		MaxPerClient int `json:"max_per_client"`
		Steps        []limitStep
	}
	Seal []struct {
		Name, Key, Account, Nonce, Text, Sealed string
		OK                                      bool `json:"ok"`
	}
	SSOConfig []struct {
		Name              string
		Env               map[string]string
		On, Problem       bool
		ProviderTwoFactor bool `json:"provider_two_factor"`
		Scopes            []string
	} `json:"sso_config"`
	SSOClient []struct {
		Name  string
		Env   map[string]string
		Steps []struct {
			Op, Account, Want, State, Binding, Code, Error, Link, Key string
			AuthorizationEndpoint                                     string `json:"authorization_endpoint"`
			Seconds                                                   int64
			HTTP                                                      []ssoHTTP `json:"http"`
		}
	} `json:"sso_client"`
}

func load21(t *testing.T) cases21 {
	t.Helper()
	b, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		b, err = os.ReadFile("../../conformance/cases.json")
	}
	if err != nil {
		t.Fatal(err)
	}
	var c cases21
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Limiter) == 0 || len(c.Seal) == 0 || len(c.SSOConfig) == 0 || len(c.SSOClient) == 0 {
		t.Fatal("cases.json is missing a 2.1 section")
	}
	return c
}

func TestConformanceLimiter(t *testing.T) {
	for _, c := range load21(t).Limiter {
		now := time.Unix(1800000000, 0)
		l := &Limiter{MaxPerClient: c.MaxPerClient, Now: func() time.Time { return now }}
		var run func(steps []limitStep, at string)
		run = func(steps []limitStep, at string) {
			for i, st := range steps {
				key := LimitKey(st.Client, st.Name)
				switch st.Op {
				case "fail":
					for range st.Times {
						l.Fail(key)
					}
				case "spray":
					for n := range st.Count {
						for range st.Times {
							l.Fail(LimitKey(st.Client, fmt.Sprintf("%s%d", st.Prefix, n)))
						}
					}
				case "success":
					l.Success(key)
				case "advance":
					now = now.Add(time.Duration(st.Seconds) * time.Second)
				case "repeat":
					for range st.Times {
						run(st.Steps, fmt.Sprintf("%s%d.", at, i))
					}
				case "blocked":
					if got := l.Blocked(key); got != st.Want {
						t.Errorf("%s step %s%d: blocked %v want %v", c.Name, at, i, got, st.Want)
					}
				default:
					t.Fatalf("unknown op %q", st.Op)
				}
			}
		}
		run(c.Steps, "")
	}
}

func TestLimiterKeyWithoutAddress(t *testing.T) {
	l := &Limiter{}
	for i := range 200 {
		l.Fail(fmt.Sprint("own key ", i))
	}
	if l.Blocked("own key 1") || l.Blocked("other") {
		t.Fatal("a key without an address must not count toward an address")
	}
}

func TestConformanceSeal(t *testing.T) {
	for _, c := range load21(t).Seal {
		key, _ := hex.DecodeString(c.Key)
		s, err := NewSealer(key)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.Open(c.Sealed, c.Account)
		if c.OK && (err != nil || got != c.Text) || !c.OK && (!errors.Is(err, ErrSealed) || got != "") {
			t.Errorf("%s: Open %q %v", c.Name, got, err)
		}
		if c.Nonce != "" {
			nonce, _ := hex.DecodeString(c.Nonce)
			if got, err := s.seal(nonce, c.Text, c.Account); err != nil || got != c.Sealed {
				t.Errorf("%s: seal %q %v want %q", c.Name, got, err, c.Sealed)
			}
		}
	}
}

func TestSealerKeyFile(t *testing.T) {
	dir := t.TempDir()
	if got := KeyPath("", dir, ""); got != filepath.Join(dir, "signin.key") {
		t.Fatal(got)
	}
	if got := KeyPath(" /keys/k ", dir, "totp.key"); got != "/keys/k" {
		t.Fatal(got)
	}
	path := KeyPath("", filepath.Join(dir, "sub"), "totp.key")
	s, err := OpenSealer(path)
	if err != nil || !s.Created() {
		t.Fatalf("first start: %v %v", s, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Size() != KeyLen || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", fi, err)
	}
	a, err := s.Seal("secret", "user:1")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := s.Seal("secret", "user:1"); a == b {
		t.Fatal("the nonce must be random")
	}
	if _, err := s.Seal("secret", ""); err == nil {
		t.Fatal("Seal without an account must fail")
	}
	again, err := OpenSealer(path)
	if err != nil || again.Created() {
		t.Fatalf("second start: %v", err)
	}
	if got, err := again.Open(a, "user:1"); err != nil || got != "secret" {
		t.Fatalf("%q %v", got, err)
	}
	for _, n := range []int{0, 31, 33} {
		bad := filepath.Join(dir, "bad.key")
		os.WriteFile(bad, make([]byte, n), 0o600)
		if _, err := OpenSealer(bad); err == nil {
			t.Fatalf("a %d-byte key file must be refused", n)
		}
		if fi, _ := os.Stat(bad); fi.Size() != int64(n) {
			t.Fatal("a damaged key file must not be replaced")
		}
	}
	if _, err := NewSealer(make([]byte, 16)); err == nil {
		t.Fatal("a 16-byte key must be refused")
	}
}

func TestSealerKeyFileRace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "signin.key")
	var wg sync.WaitGroup
	var mu sync.Mutex
	made := 0
	var all []*Sealer
	for range 20 {
		wg.Go(func() {
			s, err := OpenSealer(path)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
				return
			}
			if s.Created() {
				made++
			}
			all = append(all, s)
		})
	}
	wg.Wait()
	if made != 1 || len(all) != 20 {
		t.Fatalf("%d of %d made the key file, want 1 of 20", made, len(all))
	}
	sealed, _ := all[0].Seal("x", "user:1")
	for _, s := range all {
		if got, err := s.Open(sealed, "user:1"); err != nil || got != "x" {
			t.Fatal("two starts use different keys")
		}
	}
}

func TestConformanceSSOConfig(t *testing.T) {
	for _, c := range load21(t).SSOConfig {
		s, err := NewSSO(SSOConfigFromEnv(func(k string) string { return c.Env[k] }))
		if (s != nil) != c.On || (err != nil) != c.Problem {
			t.Errorf("%s: %v %v", c.Name, s != nil, err)
			continue
		}
		if s == nil {
			continue
		}
		scope, _ := s.oidc.scope()
		if s.Config.ProviderTwoFactor != c.ProviderTwoFactor || !reflect.DeepEqual(strings.Fields(scope), c.Scopes) {
			t.Errorf("%s: %v %q", c.Name, s.Config.ProviderTwoFactor, scope)
		}
	}
}

// scripted answers the provider requests of one step and checks each one.
type scripted struct {
	t         *testing.T
	name      string
	want      []ssoHTTP
	challenge string
	nonce     string
}

func (p *scripted) RoundTrip(r *http.Request) (*http.Response, error) {
	if len(p.want) == 0 {
		p.t.Errorf("%s: unexpected request %s %s", p.name, r.Method, r.URL)
		return nil, errors.New("unexpected")
	}
	x := p.want[0]
	p.want = p.want[1:]
	if r.Method != x.Method || r.URL.String() != x.URL {
		p.t.Errorf("%s: %s %s want %s %s", p.name, r.Method, r.URL, x.Method, x.URL)
	}
	if x.Method == "POST" {
		b, _ := io.ReadAll(r.Body)
		q, _ := url.ParseQuery(string(b))
		if PKCEChallenge(q.Get("code_verifier")) != p.challenge {
			p.t.Errorf("%s: code_verifier does not fit the challenge", p.name)
		}
		q.Del("code_verifier")
		got := map[string]string{}
		for k := range q {
			got[k] = q.Get(k)
		}
		if !reflect.DeepEqual(got, x.Form) || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			p.t.Errorf("%s: token form %v want %v", p.name, got, x.Form)
		}
	}
	if x.Fail {
		return nil, errors.New("connection refused")
	}
	body := string(x.JSON)
	if x.Text != nil {
		body = *x.Text
	}
	if x.Claims != nil {
		c := map[string]any{"nonce": p.nonce}
		for k, v := range x.Claims {
			c[k] = v
		}
		b, _ := json.Marshal(map[string]any{"access_token": "at", "id_token": jwtPart(map[string]string{"alg": "RS256"}) + "." + jwtPart(c) + ".c2ln"})
		body = string(b)
	}
	h := http.Header{}
	if x.Location != "" {
		h.Set("Location", x.Location)
	}
	return &http.Response{StatusCode: x.Status, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestConformanceSSOClient(t *testing.T) {
	for _, c := range load21(t).SSOClient {
		now := time.Unix(1800000000, 0)
		s, err := NewSSO(SSOConfigFromEnv(func(k string) string { return c.Env[k] }))
		if err != nil || s == nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		p := &scripted{t: t, name: c.Name}
		s.Transport, s.Now = p, func() time.Time { return now }
		state, binding := "", ""
		kind := func(err error) string {
			if err == nil {
				return "ok"
			}
			return SSOKind(err)
		}
		for i, st := range c.Steps {
			p.name, p.want = fmt.Sprintf("%s step %d", c.Name, i), st.HTTP
			switch st.Op {
			case "advance":
				now = now.Add(time.Duration(st.Seconds) * time.Second)
			case "begin":
				w := httptest.NewRecorder()
				to, err := s.Begin(w, httptest.NewRequest("GET", "/start", nil), st.Account, true)
				if kind(err) != st.Want {
					t.Fatalf("%s: %v want %s", p.name, err, st.Want)
				}
				if err != nil {
					if to != "" || len(w.Result().Cookies()) != 0 {
						t.Errorf("%s: a failed start must set nothing", p.name)
					}
					break
				}
				if !strings.HasPrefix(to, st.AuthorizationEndpoint) {
					t.Errorf("%s: %s want %s", p.name, to, st.AuthorizationEndpoint)
				}
				u, _ := url.Parse(to)
				state, p.nonce, p.challenge = u.Query().Get("state"), u.Query().Get("nonce"), u.Query().Get("code_challenge")
				ck := w.Result().Cookies()
				if len(ck) != 1 || ck[0].Name != SSOCookie || !ck[0].HttpOnly || !ck[0].Secure || ck[0].MaxAge != 600 || ck[0].SameSite != http.SameSiteLaxMode {
					t.Fatalf("%s: binding cookie %v", p.name, ck)
				}
				binding = ck[0].Value
			case "finish":
				q := url.Values{"code": {st.Code}, "state": {state}}
				if st.State != "last" {
					q.Set("state", st.State)
				}
				if st.Error != "" {
					q.Set("error", st.Error)
				}
				r := httptest.NewRequest("GET", "/callback?"+q.Encode(), nil)
				switch st.Binding {
				case "last":
					r.AddCookie(&http.Cookie{Name: SSOCookie, Value: binding})
				case "none":
				default:
					r.AddCookie(&http.Cookie{Name: SSOCookie, Value: st.Binding})
				}
				w := httptest.NewRecorder()
				claims, link, err := s.Finish(w, r, true)
				if kind(err) != st.Want {
					t.Fatalf("%s: %v want %s", p.name, err, st.Want)
				}
				if ck := w.Result().Cookies(); len(ck) != 1 || ck[0].Name != SSOCookie || ck[0].MaxAge >= 0 {
					t.Errorf("%s: the binding cookie must be deleted: %v", p.name, ck)
				}
				if err == nil && (link != st.Link || claims.Key() != st.Key) {
					t.Errorf("%s: link %q key %q", p.name, link, claims.Key())
				}
			default:
				t.Fatalf("unknown op %q", st.Op)
			}
			if len(p.want) != 0 {
				t.Errorf("%s: %d expected requests were not made", p.name, len(p.want))
			}
		}
	}
}

func TestSSOOverHTTP(t *testing.T) {
	// A real server: redirects are not followed, a long answer is refused, one discovery for many starts.
	var mu sync.Mutex
	discoveries, elsewhere := 0, 0
	mode := "redirect"
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	doc := func() []byte {
		b, _ := json.Marshal(map[string]any{"issuer": srv.URL, "authorization_endpoint": srv.URL + "/a", "token_endpoint": srv.URL + "/t"})
		return b
	}
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		elsewhere++
		mu.Unlock()
		w.Write(doc())
	})
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		discoveries++
		m := mode
		mu.Unlock()
		switch m {
		case "redirect":
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		case "long":
			w.Write(append([]byte(strings.Repeat(" ", SSOMaxAnswer)), doc()...))
		default:
			w.Write(doc())
		}
	})
	s, err := NewSSO(SSOConfig{Issuer: srv.URL, ClientID: "app", RedirectURL: "http://app.test/cb"})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"redirect", "long"} {
		mode = m
		if err := s.Discover(context.Background()); SSOKind(err) != "discovery" {
			t.Fatalf("%s: %v", m, err)
		}
	}
	mode, discoveries = "good", 0
	now := time.Now()
	s.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	for round := range 2 {
		var wg sync.WaitGroup
		for range 30 {
			wg.Go(func() {
				if _, err := s.Begin(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), "", false); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if discoveries != round+1 || elsewhere != 0 {
			t.Fatalf("%d discovery requests (want %d), %d followed redirects", discoveries, round+1, elsewhere)
		}
		mu.Lock()
		now = now.Add(SSORefresh)
		mu.Unlock()
	}
}

func TestSSOConfigHidesSecret(t *testing.T) {
	c := SSOConfig{Issuer: "https://idp.test", ClientSecret: "do-not-print"}
	for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
		if strings.Contains(fmt.Sprintf(f, c), "do-not-print") {
			t.Errorf("%s prints the client secret", f)
		}
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSSOWaitingStartsShareOneFailure(t *testing.T) {
	s, err := NewSSO(SSOConfig{Issuer: "https://idp.test", ClientID: "app", RedirectURL: "https://app.test/cb"})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var started sync.WaitGroup
	started.Add(20)
	s.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 { // fail only when all 20 are waiting
			started.Wait()
			time.Sleep(500 * time.Millisecond)
		}
		return nil, errors.New("connection refused")
	})
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			started.Done()
			if err := s.Discover(context.Background()); SSOKind(err) != "discovery" {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d discovery requests, want 1", n)
	}
	if s.Discover(context.Background()); calls.Load() != 2 {
		t.Fatal("without a document every new start tries again")
	}
}
