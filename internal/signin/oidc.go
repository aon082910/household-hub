// Vendored from aon082910/aon-signin go/signin at commit b038548 (AoN Sign-In Spec 2.1.0).
// Do not edit here: fix aon-signin, then copy the files again.

package signin

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// OIDC settings (S-OIDC-2, S-OIDC-5).
const (
	OIDCStateTTL     = 10 * time.Minute
	OIDCLeeway       = 60 * time.Second
	OIDCMaxIDToken   = 16 << 10
	OIDCMaxPending   = 1000
	OIDCDefaultScope = "openid profile email"
	// SSOLimitName is the username part of the limiter key for OIDC start and callback (S-OIDC-10):
	// LimitKey(client, SSOLimitName).
	SSOLimitName = "(single sign-on)"
)

// OIDCError is the error of every OIDC check. Kind says which rule failed:
// "config", "state", "provider", "binding", "code", "malformed", "alg", "iss", "aud", "azp", "exp",
// "iat", "nbf", "nonce", "sub", "endpoint", "discovery", "full", "id_token" (2.0.1: the token answer
// has no id_token, IDTokenFrom), "token" (2.1, sso.go: the token endpoint could not be reached or refused).
// The message is safe to log; it holds no code, token, state or nonce (S-LOG-1).
type OIDCError struct{ Kind string }

func (e *OIDCError) Error() string { return "signin: OIDC sign-in refused (" + e.Kind + ")" }

func oidcErr(kind string) error { return &OIDCError{Kind: kind} }

var b64url = base64.RawURLEncoding

// PKCEChallenge is the S256 code challenge of a code verifier (RFC 7636).
func PKCEChallenge(verifier string) string {
	s := sha256.Sum256([]byte(verifier))
	return b64url.EncodeToString(s[:])
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.Unmap().IsLoopback()
}

// CheckEndpoint applies the endpoint rule of S-OIDC-5 and S-OIDC-6: https, or http to a loopback host;
// a host; no user name, password or fragment.
func CheckEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || strings.Contains(raw, "#") {
		return oidcErr("endpoint")
	}
	host := u.Hostname()
	if host == "" {
		return oidcErr("endpoint")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if loopbackHost(host) {
			return nil
		}
	}
	return oidcErr("endpoint")
}

func trimIssuer(s string) string { return strings.TrimRight(s, "/") }

// SubjectKey is the account key of an outside identity: "<issuer>|<sub>", issuer without trailing "/" (S-OIDC-7).
func SubjectKey(issuer, sub string) string { return trimIssuer(issuer) + "|" + sub }

// CheckDiscovery checks a provider's discovery document (S-OIDC-6). The app fetches
// <issuer>/.well-known/openid-configuration without following redirects and decodes it into doc.
func CheckDiscovery(issuer string, doc map[string]any) error {
	iss, ok := doc["issuer"].(string)
	if !ok || trimIssuer(iss) != trimIssuer(issuer) {
		return oidcErr("discovery")
	}
	for _, k := range []string{"authorization_endpoint", "token_endpoint", "userinfo_endpoint"} {
		v, present := doc[k]
		if !present && k == "userinfo_endpoint" {
			continue
		}
		s, ok := v.(string)
		if !ok || CheckEndpoint(s) != nil {
			return oidcErr("discovery")
		}
	}
	return nil
}

// IDTokenFrom takes the id_token out of the token endpoint's decoded JSON answer (S-OIDC-5). A missing,
// empty or non-string id_token is OIDCError{Kind: "id_token"}: the sign-in fails. Pass the result to
// CheckIDToken.
func IDTokenFrom(answer map[string]any) (string, error) {
	s, ok := answer["id_token"].(string)
	if !ok || s == "" {
		return "", oidcErr("id_token")
	}
	return s, nil
}

// SSONeedsSecondStep says whether an SSO sign-in must still pass the app's own second step (S-OIDC-8,
// S-OIDC-10, 2.0.1). Only a hand-bound admin account does, and only while the app setting
// OIDC_PROVIDER_2FA (providerTwoFactor; off by default) is off. Turn that setting on only when the
// app's client at the provider requires the provider's second factor (Authelia: authorization_policy:
// two_factor). Other SSO accounts never get the app's second step. admin means "this key was bound by hand"
// (2.0.2), not "the account is an admin now": pass true for every hand-bound key, so a demoted admin keeps
// the second step.
func SSONeedsSecondStep(admin, providerTwoFactor bool) bool { return admin && !providerTwoFactor }

// IDClaims are the checked claims of an ID token.
type IDClaims struct {
	Issuer  string
	Subject string
	Claims  map[string]any // all claims, for email, preferred_username, amr ...
}

// Key is SubjectKey(Issuer, Subject).
func (c IDClaims) Key() string { return SubjectKey(c.Issuer, c.Subject) }

func decodePart(p string, into any) bool {
	for _, ch := range p {
		if !(ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
			return false
		}
	}
	raw, err := b64url.DecodeString(p)
	if err != nil || !utf8.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(into) != nil || d.More() {
		return false
	}
	return true
}

func claimNumber(c map[string]any, name string) (float64, bool) {
	n, ok := c[name].(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// CheckIDToken checks an ID token from the token endpoint (S-OIDC-5). Its signature is not checked:
// the token came straight from the token endpoint over TLS (OIDC Core 3.1.3.7), so that endpoint must
// pass CheckEndpoint. nonce is the pending sign-in's nonce (OIDCCallback.Nonce).
func CheckIDToken(idToken, issuer, clientID, nonce string, now time.Time) (IDClaims, error) {
	var none IDClaims
	if idToken == "" || len(idToken) > OIDCMaxIDToken {
		return none, oidcErr("malformed")
	}
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return none, oidcErr("malformed")
	}
	var header, c map[string]any
	if !decodePart(parts[0], &header) || header == nil || !decodePart(parts[1], &c) || c == nil {
		return none, oidcErr("malformed")
	}
	if alg, ok := header["alg"].(string); !ok || alg == "" || strings.EqualFold(alg, "none") {
		return none, oidcErr("alg")
	}
	if iss, ok := c["iss"].(string); !ok || trimIssuer(iss) != trimIssuer(issuer) {
		return none, oidcErr("iss")
	}
	var auds []string
	switch a := c["aud"].(type) {
	case string:
		auds = []string{a}
	case []any:
		for _, x := range a {
			s, ok := x.(string)
			if !ok {
				return none, oidcErr("aud")
			}
			auds = append(auds, s)
		}
	default:
		return none, oidcErr("aud")
	}
	found := false
	for _, a := range auds {
		if clientID != "" && a == clientID {
			found = true
		}
	}
	if !found {
		return none, oidcErr("aud")
	}
	azp, hasAzp := c["azp"]
	if len(auds) > 1 && !hasAzp {
		return none, oidcErr("azp")
	}
	if hasAzp {
		if s, ok := azp.(string); !ok || s != clientID {
			return none, oidcErr("azp")
		}
	}
	t := float64(now.Unix())
	lee := OIDCLeeway.Seconds()
	if exp, ok := claimNumber(c, "exp"); !ok || t > exp+lee {
		return none, oidcErr("exp")
	}
	if iat, ok := claimNumber(c, "iat"); !ok || iat > t+lee {
		return none, oidcErr("iat")
	}
	if _, present := c["nbf"]; present {
		if nbf, ok := claimNumber(c, "nbf"); !ok || nbf > t+lee {
			return none, oidcErr("nbf")
		}
	}
	got, _ := c["nonce"].(string)
	if nonce == "" || subtle.ConstantTimeCompare([]byte(got), []byte(nonce)) != 1 {
		return none, oidcErr("nonce")
	}
	sub, ok := c["sub"].(string)
	if !ok || sub == "" || utf8.RuneCountInString(sub) > 255 {
		return none, oidcErr("sub")
	}
	return IDClaims{Issuer: trimIssuer(issuer), Subject: sub, Claims: c}, nil
}

// OIDC is one provider configuration plus its pending sign-ins (S-OIDC-1 to S-OIDC-4). Safe for
// concurrent use. The app fills the fields from its settings and the discovery document (CheckDiscovery).
type OIDC struct {
	Issuer                string   // OIDC_ISSUER, for example https://authelia.aonserver.com
	ClientID              string   // OIDC_CLIENT_ID
	RedirectURL           string   // OIDC_REDIRECT_URL: the full callback address registered at the provider (S-OIDC-9)
	AuthorizationEndpoint string   // from discovery
	Scopes                []string // nil: openid profile email
	Max                   int      // pending sign-ins (default OIDCMaxPending)
	Now                   func() time.Time

	mu      sync.Mutex
	pending map[string]*oidcPending // key: state
}

type oidcPending struct {
	verifier, nonce, binding string // binding: HashToken of the cookie value
	link                     string // StartLink's account; "" for a sign-in
	expires                  time.Time
}

// OIDCStart is what Start returns: send the browser to URL, and put Binding in a cookie
// (SessionCookie(name, Binding, secure, OIDCStateTTL), a name other than the session cookie).
type OIDCStart struct{ URL, Binding string }

// OIDCCallback is what a good callback gives: post TokenForm(cb) to the token endpoint, then check
// the answer's id_token with CheckIDToken(idToken, issuer, clientID, cb.Nonce, now).
// Link is the account given to StartLink, or "" for a sign-in started with Start (S-OIDC-8).
type OIDCCallback struct{ Code, Verifier, Nonce, RedirectURL, Link string }

func (o *OIDC) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

func (o *OIDC) scope() (string, bool) {
	sc := o.Scopes
	if len(sc) == 0 {
		return OIDCDefaultScope, true
	}
	for _, s := range sc {
		if s == "openid" {
			return strings.Join(sc, " "), true
		}
	}
	return "", false
}

// Start makes a new sign-in (S-OIDC-1 to S-OIDC-3).
func (o *OIDC) Start() (OIDCStart, error) { return o.start("") }

// StartLink starts a link round-trip for a signed-in account (S-OIDC-8 hand bind): the same flow as
// Start, but the callback returns Link = account. The app binds the ID token's key to that account
// only if the session making the callback is still that account; it makes no new session. An empty
// account is OIDCError{Kind: "config"}.
func (o *OIDC) StartLink(account string) (OIDCStart, error) {
	if account == "" {
		return OIDCStart{}, oidcErr("config")
	}
	return o.start(account)
}

func (o *OIDC) start(link string) (OIDCStart, error) {
	scope, ok := o.scope()
	ru, err := url.Parse(o.RedirectURL)
	if !ok || o.ClientID == "" || err != nil || !ru.IsAbs() || ru.Host == "" ||
		CheckEndpoint(o.Issuer) != nil || CheckEndpoint(o.AuthorizationEndpoint) != nil {
		return OIDCStart{}, oidcErr("config")
	}
	state, nonce, verifier, binding := NewToken(""), NewToken(""), NewToken(""), NewToken("")
	max := o.Max
	if max <= 0 {
		max = OIDCMaxPending
	}
	o.mu.Lock()
	if o.pending == nil {
		o.pending = map[string]*oidcPending{}
	}
	now := o.now()
	if len(o.pending) >= max {
		for k, p := range o.pending {
			if !now.Before(p.expires) {
				delete(o.pending, k)
			}
		}
		if len(o.pending) >= max {
			o.mu.Unlock()
			return OIDCStart{}, oidcErr("full")
		}
	}
	o.pending[state] = &oidcPending{verifier: verifier, nonce: nonce, binding: HashToken(binding), link: link, expires: now.Add(OIDCStateTTL)}
	o.mu.Unlock()

	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", o.ClientID)
	q.Set("redirect_uri", o.RedirectURL)
	q.Set("scope", scope)
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", PKCEChallenge(verifier))
	q.Set("code_challenge_method", "S256")
	sep := "?"
	if strings.Contains(o.AuthorizationEndpoint, "?") {
		sep = "&"
	}
	return OIDCStart{URL: o.AuthorizationEndpoint + sep + q.Encode(), Binding: binding}, nil
}

// Callback checks the provider's return (S-OIDC-4). query is the callback's query; binding is the
// value of the binding cookie ("" if missing). The pending sign-in is used up whatever the outcome.
func (o *OIDC) Callback(query url.Values, binding string) (OIDCCallback, error) {
	state := query.Get("state")
	o.mu.Lock()
	p := o.pending[state]
	if p != nil {
		delete(o.pending, state)
	}
	now := o.now()
	o.mu.Unlock()
	if state == "" || p == nil || !now.Before(p.expires) {
		return OIDCCallback{}, oidcErr("state")
	}
	if query.Get("error") != "" {
		return OIDCCallback{}, oidcErr("provider")
	}
	if subtle.ConstantTimeCompare([]byte(HashToken(binding)), []byte(p.binding)) != 1 || binding == "" {
		return OIDCCallback{}, oidcErr("binding")
	}
	code := query.Get("code")
	if code == "" {
		return OIDCCallback{}, oidcErr("code")
	}
	return OIDCCallback{Code: code, Verifier: p.verifier, Nonce: p.nonce, RedirectURL: o.RedirectURL, Link: p.link}, nil
}

// TokenForm is the body of the token request (S-OIDC-4). A confidential client adds its secret
// (client_secret, or HTTP basic auth) from its settings.
func (o *OIDC) TokenForm(cb OIDCCallback) url.Values {
	f := url.Values{}
	f.Set("grant_type", "authorization_code")
	f.Set("code", cb.Code)
	f.Set("redirect_uri", cb.RedirectURL)
	f.Set("client_id", o.ClientID)
	f.Set("code_verifier", cb.Verifier)
	return f
}

// CheckIDToken is CheckIDToken with this provider's issuer and client ID.
func (o *OIDC) CheckIDToken(idToken string, cb OIDCCallback) (IDClaims, error) {
	return CheckIDToken(idToken, o.Issuer, o.ClientID, cb.Nonce, o.now())
}
