// Vendored from aon082910/aon-signin go/signin at commit b038548 (AoN Sign-In Spec 2.1.0).
// Do not edit here: fix aon-signin, then copy the files again.

package signin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Optional part (2.1): the HTTP side of single sign-on (S-OIDC-11). It reads the provider's discovery
// document, sets and deletes the binding cookie, posts to the token endpoint and checks the ID token. It
// knows no accounts and no limiter: the app decides which account a key belongs to (S-OIDC-7, S-OIDC-8) and
// counts tries (S-OIDC-10). An app without single sign-on calls nothing here.

const (
	// SSOCookie is the default name of the binding cookie (S-OIDC-3). Browsers share cookies between ports
	// of one host, so apps on one server SHOULD each set their own (SSO.Cookie).
	SSOCookie = "aon_oidc"
	// SSOTimeout is the time one provider request may take.
	SSOTimeout = 15 * time.Second
	// SSORefresh is how long a discovery document is used before it is read again.
	SSORefresh = 6 * time.Hour
	// SSORetry is how long the last good document is used after a refresh failed.
	SSORetry = time.Minute
	// SSOMaxAnswer is the longest provider answer that is read, in bytes.
	SSOMaxAnswer = 64 << 10
)

// SSOConfig are the single sign-on settings (section 11).
type SSOConfig struct {
	Issuer       string   // OIDC_ISSUER, for example https://authelia.aonserver.com
	ClientID     string   // OIDC_CLIENT_ID
	ClientSecret string   // OIDC_CLIENT_SECRET, "" for a public client; never in a log or a template (S-OIDC-9)
	RedirectURL  string   // OIDC_REDIRECT_URL: the full callback address registered at the provider
	Scopes       []string // OIDC_SCOPES (optional); nil: openid profile email
	// ProviderTwoFactor is OIDC_PROVIDER_2FA (off by default): the second argument of SSONeedsSecondStep.
	ProviderTwoFactor bool
}

// SSOConfigFromEnv reads the OIDC_* settings, for example SSOConfigFromEnv(os.Getenv).
func SSOConfigFromEnv(getenv func(string) string) SSOConfig {
	get := func(k string) string { return strings.TrimSpace(getenv(k)) }
	c := SSOConfig{
		Issuer:       get("OIDC_ISSUER"),
		ClientID:     get("OIDC_CLIENT_ID"),
		ClientSecret: get("OIDC_CLIENT_SECRET"),
		RedirectURL:  get("OIDC_REDIRECT_URL"),
		Scopes:       strings.Fields(strings.ReplaceAll(get("OIDC_SCOPES"), ",", " ")),
	}
	switch strings.ToLower(get("OIDC_PROVIDER_2FA")) {
	case "1", "true", "yes", "on":
		c.ProviderTwoFactor = true
	}
	return c
}

// String leaves the client secret out, so a logged config does not leak it.
func (c SSOConfig) String() string {
	return fmt.Sprintf("{Issuer:%s ClientID:%s RedirectURL:%s}", c.Issuer, c.ClientID, c.RedirectURL)
}

// GoString is String (for %#v).
func (c SSOConfig) GoString() string { return c.String() }

func (c SSOConfig) complete() bool { return c.Issuer != "" && c.ClientID != "" && c.RedirectURL != "" }

// SSO is one configured provider. Safe for concurrent use. Set the exported fields before the first use.
type SSO struct {
	Config SSOConfig
	Cookie string // name of the binding cookie; "": SSOCookie
	// Transport makes the provider requests (nil: http.DefaultTransport). Redirects are never followed and
	// SSOTimeout always holds, whatever the transport.
	Transport http.RoundTripper
	Now       func() time.Time

	fetch sync.Mutex // one discovery request at a time
	mu    sync.Mutex // guards what follows, and oidc.AuthorizationEndpoint
	oidc  *OIDC
	token string // token endpoint, from discovery; "" until the first good document
	until time.Time
	tries int   // finished discovery requests
	err   error // why the last one failed; nil after a good one
}

// NewSSO returns (nil, nil) while single sign-on is off: OIDC_ISSUER, OIDC_CLIENT_ID and OIDC_REDIRECT_URL
// are not all set. Then the app shows no button and its routes answer 404. An unusable setting is an error:
// log it and treat single sign-on as off.
func NewSSO(c SSOConfig) (*SSO, error) {
	if !c.complete() {
		return nil, nil
	}
	if CheckEndpoint(c.Issuer) != nil {
		return nil, errors.New("OIDC_ISSUER must be an https address (http only to this machine)")
	}
	u, err := url.Parse(c.RedirectURL)
	if err != nil || u.Host == "" || strings.Contains(c.RedirectURL, "#") || !(strings.EqualFold(u.Scheme, "https") || strings.EqualFold(u.Scheme, "http")) {
		return nil, errors.New("OIDC_REDIRECT_URL must be the full callback address registered at the provider")
	}
	o := &OIDC{Issuer: c.Issuer, ClientID: c.ClientID, RedirectURL: c.RedirectURL, Scopes: c.Scopes}
	if _, ok := o.scope(); !ok {
		return nil, errors.New("OIDC_SCOPES must contain openid")
	}
	s := &SSO{Config: c, oidc: o}
	o.Now = s.now
	return s, nil
}

func (s *SSO) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *SSO) cookie() string {
	if s.Cookie != "" {
		return s.Cookie
	}
	return SSOCookie
}

// do sends one provider request and decodes the JSON object of a 200 answer. It follows no redirect (S-OIDC-6).
func (s *SSO) do(req *http.Request) (map[string]any, error) {
	client := http.Client{
		Transport:     s.Transport,
		Timeout:       SSOTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, SSOMaxAnswer+1))
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if len(body) > SSOMaxAnswer || json.Unmarshal(body, &doc) != nil || doc == nil {
		return nil, errors.New("the answer is not a JSON object")
	}
	return doc, nil
}

// Discover reads the provider's discovery document if there is none yet or it is older than SSORefresh. Begin
// calls it, so an app needs it only to log at start whether the provider can be reached. A failed refresh
// keeps the last good document. Without one the error is OIDCError{Kind: "discovery"} with the reason
// (safe to log). Calls that wait for a running request share its answer, so a provider that does not answer
// makes them wait once and not one after the other.
func (s *SSO) Discover(ctx context.Context) error {
	fresh := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.token != "" && s.now().Before(s.until)
	}
	if fresh() {
		return nil
	}
	s.mu.Lock()
	seen := s.tries
	s.mu.Unlock()
	s.fetch.Lock()
	defer s.fetch.Unlock()
	if fresh() { // another request read it meanwhile
		return nil
	}
	s.mu.Lock()
	tries, last := s.tries, s.err
	s.mu.Unlock()
	if tries != seen && last != nil { // another request failed meanwhile
		return last
	}
	ctx = context.WithoutCancel(ctx) // others may wait for this answer; SSOTimeout still holds
	var doc map[string]any
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, trimIssuer(s.Config.Issuer)+"/.well-known/openid-configuration", nil)
	if err == nil {
		doc, err = s.do(req)
	}
	if err == nil {
		err = CheckDiscovery(s.Config.Issuer, doc)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tries++
	s.err = nil
	if err != nil {
		if s.token != "" {
			s.until = s.now().Add(SSORetry)
			return nil
		}
		s.err = fmt.Errorf("%w: %w", oidcErr("discovery"), err)
		return s.err
	}
	s.oidc.AuthorizationEndpoint, _ = doc["authorization_endpoint"].(string)
	s.token, _ = doc["token_endpoint"].(string)
	s.until = s.now().Add(SSORefresh)
	return nil
}

// Begin starts a sign-in (account "") or a link round-trip for account (S-OIDC-8 hand bind). It sets the
// binding cookie and returns the address to redirect the browser to. secure is Proxies.IsHTTPS(r) (S-SESS-2).
// Check the limiter first (S-OIDC-10). The errors are OIDCErrors: SSOKind(err) is safe to log.
func (s *SSO) Begin(w http.ResponseWriter, r *http.Request, account string, secure bool) (string, error) {
	if err := s.Discover(r.Context()); err != nil {
		return "", err
	}
	s.mu.Lock() // Start reads AuthorizationEndpoint, which a refresh writes
	var start OIDCStart
	var err error
	if account == "" {
		start, err = s.oidc.Start()
	} else {
		start, err = s.oidc.StartLink(account)
	}
	s.mu.Unlock()
	if err != nil {
		return "", err
	}
	http.SetCookie(w, SessionCookie(s.cookie(), start.Binding, secure, OIDCStateTTL))
	return start.URL, nil
}

// Finish handles the callback (S-OIDC-4, S-OIDC-5): it deletes the binding cookie, checks state and binding,
// trades the code at the token endpoint and checks the ID token. link is the account a link round-trip was
// started for: bind claims.Key() only if the request's session is that account, and make no session
// (S-OIDC-8). link "" is a sign-in. Every error is an OIDCError; kind "token" means the token endpoint could
// not be reached, refused the code or gave an unusable answer.
func (s *SSO) Finish(w http.ResponseWriter, r *http.Request, secure bool) (claims IDClaims, link string, err error) {
	binding := ""
	if ck, err := r.Cookie(s.cookie()); err == nil {
		binding = ck.Value
	}
	http.SetCookie(w, SessionCookie(s.cookie(), "", secure, 0))
	cb, err := s.oidc.Callback(r.URL.Query(), binding)
	if err != nil {
		return IDClaims{}, "", err
	}
	form := s.oidc.TokenForm(cb)
	if s.Config.ClientSecret != "" {
		form.Set("client_secret", s.Config.ClientSecret) // client_secret_post
	}
	s.mu.Lock()
	token := s.token
	s.mu.Unlock()
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, token, strings.NewReader(form.Encode()))
	if err != nil {
		return IDClaims{}, cb.Link, oidcErr("token")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	answer, err := s.do(req)
	if err != nil {
		return IDClaims{}, cb.Link, oidcErr("token")
	}
	idToken, err := IDTokenFrom(answer)
	if err != nil {
		return IDClaims{}, cb.Link, err
	}
	claims, err = s.oidc.CheckIDToken(idToken, cb)
	return claims, cb.Link, err
}

// SSOKind is the OIDCError kind of err for the log ("state", "token", ...), or "error" for another error.
func SSOKind(err error) string {
	var oe *OIDCError
	if errors.As(err, &oe) {
		return oe.Kind
	}
	return "error"
}
