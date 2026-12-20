// Package sso is single sign-on with OpenID Connect (AoN Sign-In Spec 2.0.1, section 11). The
// vendored module internal/signin makes the sign-in address, keeps the pending sign-ins and checks
// the callback and the ID token. This package does the HTTP requests the module leaves to the app:
// the discovery document and the token request. It knows no accounts: the app decides which account
// a key belongs to (S-OIDC-7, S-OIDC-8).
//
// Single sign-on is off until OIDC_ISSUER, OIDC_CLIENT_ID and OIDC_REDIRECT_URL are set (plus
// OIDC_CLIENT_SECRET for a confidential client). Until then New returns nil, the app shows no button
// and its routes answer 404.
//
// The same file is used by Tracking-Hub, Household-Hub, My Usage Monitor, Skill Harvester and AI-Hub;
// only the import path of signin differs.
package sso

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"hhub/internal/signin"
)

// BindingCookie carries the browser binding of a started sign-in (S-OIDC-3). It is not the session cookie.
const BindingCookie = "aon_oidc"

const (
	maxAnswer     = 64 << 10 // bytes read from the provider's answers
	refreshEvery  = 6 * time.Hour
	retryEvery    = time.Minute
	requestTimout = 15 * time.Second
)

// ErrNotReady: the provider's discovery document has not been read yet.
var ErrNotReady = errors.New("single sign-on is not ready yet: the provider could not be reached")

// Config are the settings. ClientSecret is a setting only: never in a template default or a log (S-OIDC-9).
type Config struct {
	Issuer       string // OIDC_ISSUER, for example https://authelia.aonserver.com
	ClientID     string // OIDC_CLIENT_ID
	ClientSecret string // OIDC_CLIENT_SECRET (sent as client_secret in the token request body)
	RedirectURL  string // OIDC_REDIRECT_URL: the full callback address registered at the provider
	// ProviderTwoFactor is OIDC_PROVIDER_2FA (off by default): the app's client at the provider requires
	// the provider's second factor, so a hand-bound admin's SSO sign-in skips the app's own second step
	// (S-OIDC-8, S-OIDC-10). Turn it on only when that is true (Authelia: authorization_policy: two_factor).
	ProviderTwoFactor bool
}

// FromEnv reads the OIDC_* settings.
func FromEnv(getenv func(string) string) Config {
	get := func(k string) string { return strings.TrimSpace(getenv(k)) }
	return Config{
		Issuer:            get("OIDC_ISSUER"),
		ClientID:          get("OIDC_CLIENT_ID"),
		ClientSecret:      get("OIDC_CLIENT_SECRET"),
		RedirectURL:       get("OIDC_REDIRECT_URL"),
		ProviderTwoFactor: Truthy(get("OIDC_PROVIDER_2FA")),
	}
}

// Truthy reads an on/off setting: 1, true, yes and on are on.
func Truthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// On reports whether single sign-on is configured.
func (c Config) On() bool { return c.Issuer != "" && c.ClientID != "" && c.RedirectURL != "" }

// Client is one configured provider. Safe for concurrent use.
type Client struct {
	cfg  Config
	oidc *signin.OIDC
	// HTTP makes the provider requests. It must not follow redirects (S-OIDC-6).
	HTTP *http.Client

	mu     sync.Mutex
	token  string // token endpoint, from discovery
	ready  bool
	logged bool // "ready" was logged once
}

// New returns nil when single sign-on is not configured, and an error when a setting is unusable.
func New(cfg Config) (*Client, error) {
	if !cfg.On() {
		return nil, nil
	}
	if err := signin.CheckEndpoint(cfg.Issuer); err != nil {
		return nil, errors.New("OIDC_ISSUER must be an https address (http only to this machine)")
	}
	if u, err := url.Parse(cfg.RedirectURL); err != nil || !u.IsAbs() || u.Fragment != "" {
		return nil, errors.New("OIDC_REDIRECT_URL must be the full callback address registered at the provider")
	}
	return &Client{
		cfg:  cfg,
		oidc: &signin.OIDC{Issuer: cfg.Issuer, ClientID: cfg.ClientID, RedirectURL: cfg.RedirectURL},
		HTTP: &http.Client{
			Timeout:       requestTimout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Config returns the settings.
func (c *Client) Config() Config { return c.cfg }

// SetNow sets the clock of the pending sign-ins and ID token checks (tests).
func (c *Client) SetNow(now func() time.Time) { c.oidc.Now = now }

// Ready reports whether the discovery document was read.
func (c *Client) Ready() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ready
}

func (c *Client) getJSON(ctx context.Context, req *http.Request) (map[string]any, error) {
	req.Header.Set("Accept", "application/json")
	res, err := c.HTTP.Do(req.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		return nil, errors.New("the answer is not a JSON object")
	}
	return doc, nil
}

// Discover reads <issuer>/.well-known/openid-configuration without following redirects and checks it
// (S-OIDC-6).
func (c *Client) Discover(ctx context.Context) error {
	addr := strings.TrimRight(c.cfg.Issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequest(http.MethodGet, addr, nil)
	if err != nil {
		return err
	}
	doc, err := c.getJSON(ctx, req)
	if err != nil {
		return fmt.Errorf("discovery: %w", err)
	}
	if err := signin.CheckDiscovery(c.cfg.Issuer, doc); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.oidc.AuthorizationEndpoint, _ = doc["authorization_endpoint"].(string)
	c.token, _ = doc["token_endpoint"].(string)
	c.ready = true
	return nil
}

// Keep reads the discovery document now and every few hours until ctx ends; after a failure it tries
// again every minute. It logs each change between working and failing once.
func (c *Client) Keep(ctx context.Context) {
	failing := false
	for {
		wait := refreshEvery
		if err := c.Discover(ctx); err != nil {
			wait = retryEvery
			if !failing {
				log.Printf("single sign-on: cannot read the provider's discovery document: %v", err)
			}
			failing = true
		} else if failing || !c.loggedReady() {
			log.Printf("single sign-on: provider %s ready", c.cfg.Issuer)
			failing = false
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// loggedReady is true after the first "ready" line, so it is logged once at start.
func (c *Client) loggedReady() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	done := c.logged
	c.logged = true
	return done
}

// Begin starts a sign-in (account "") or a link round-trip for account (S-OIDC-8 hand bind): it sets the
// binding cookie and returns the address to send the browser to. secure is whether the request came
// over HTTPS (S-SESS-2).
func (c *Client) Begin(w http.ResponseWriter, account string, secure bool) (string, error) {
	if !c.Ready() {
		return "", ErrNotReady
	}
	var start signin.OIDCStart
	var err error
	if account == "" {
		start, err = c.oidc.Start()
	} else {
		start, err = c.oidc.StartLink(account)
	}
	if err != nil {
		return "", err
	}
	http.SetCookie(w, signin.SessionCookie(BindingCookie, start.Binding, secure, signin.OIDCStateTTL))
	return start.URL, nil
}

// Finish checks the callback (S-OIDC-4), deletes the binding cookie, asks the token endpoint for the
// tokens without following redirects, and checks the ID token (S-OIDC-5). link is the account a link
// round-trip was started for, "" for a sign-in. Every refusal is a *signin.OIDCError; its Kind is safe to
// log (S-LOG-1). Kind "token" means the token endpoint refused or answered something unusable.
func (c *Client) Finish(ctx context.Context, w http.ResponseWriter, r *http.Request, secure bool) (claims signin.IDClaims, link string, err error) {
	binding := ""
	if ck, e := r.Cookie(BindingCookie); e == nil {
		binding = ck.Value
	}
	http.SetCookie(w, signin.SessionCookie(BindingCookie, "", secure, 0))
	cb, err := c.oidc.Callback(r.URL.Query(), binding)
	if err != nil {
		return claims, "", err
	}
	c.mu.Lock()
	tokenURL := c.token
	c.mu.Unlock()
	if tokenURL == "" {
		return claims, "", &signin.OIDCError{Kind: "token"}
	}
	form := c.oidc.TokenForm(cb)
	if c.cfg.ClientSecret != "" {
		form.Set("client_secret", c.cfg.ClientSecret) // token_endpoint_auth_method: client_secret_post
	}
	req, err := http.NewRequest(http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return claims, "", &signin.OIDCError{Kind: "token"}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	answer, err := c.getJSON(ctx, req)
	if err != nil {
		return claims, "", &signin.OIDCError{Kind: "token"}
	}
	idToken, err := signin.IDTokenFrom(answer)
	if err != nil {
		return claims, "", err
	}
	claims, err = c.oidc.CheckIDToken(idToken, cb)
	return claims, cb.Link, err
}

// Kind is the OIDCError kind of err for the log, or "error".
func Kind(err error) string {
	var oe *signin.OIDCError
	if errors.As(err, &oe) {
		return oe.Kind
	}
	if errors.Is(err, ErrNotReady) {
		return "not ready"
	}
	return "error"
}
