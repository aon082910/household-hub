package web

import (
	"errors"
	"log"
	"net/http"
	"strconv"

	"hhub/internal/core"
	"hhub/internal/signin"
)

// Single sign-on (AoN Sign-In Spec section 11). Without the OIDC_* settings sv.SSO is nil: the sign-in page
// shows no button and every route here answers 404.
//
// Only an admin who linked their own account by hand (S-OIDC-8: password, current authenticator code, a link
// round-trip at the provider) can sign in by single sign-on. That sign-in still asks for this app's code
// unless OIDC_PROVIDER_2FA is on. Single sign-on never makes an account and never matches one by name.

func (sv *Server) ssoKey(r *http.Request) string {
	return signin.LimitKey(sv.clientIP(r), signin.SSOLimitName)
}

func ssoBack(w http.ResponseWriter, r *http.Request, result string) {
	http.Redirect(w, r, "/?sso="+result, http.StatusSeeOther)
}

// ssoStart sends the browser to the provider (S-OIDC-1 to S-OIDC-3).
func (sv *Server) ssoStart(w http.ResponseWriter, r *http.Request) {
	if sv.SSO == nil {
		http.NotFound(w, r)
		return
	}
	ip := sv.clientIP(r)
	if sv.limit.Blocked(sv.ssoKey(r)) {
		ssoBack(w, r, "blocked")
		return
	}
	to, err := sv.SSO.Begin(w, r, "", sv.secureReq(r))
	if err != nil {
		sv.limit.Fail(sv.ssoKey(r))
		log.Printf("single sign-on failed: client %s, reason %s", ip, signin.SSOKind(err))
		ssoBack(w, r, "failed")
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// ssoCallback is the provider's return, for a sign-in and for a link round-trip (S-OIDC-4, S-OIDC-8).
func (sv *Server) ssoCallback(w http.ResponseWriter, r *http.Request) {
	if sv.SSO == nil {
		http.NotFound(w, r)
		return
	}
	ip := sv.clientIP(r)
	key := sv.ssoKey(r)
	if sv.limit.Blocked(key) {
		ssoBack(w, r, "blocked")
		return
	}
	claims, link, err := sv.SSO.Finish(w, r, sv.secureReq(r))
	if err != nil {
		sv.limit.Fail(key)
		log.Printf("single sign-on failed: client %s, reason %s", ip, signin.SSOKind(err)) // S-LOG-1: the kind only
		ssoBack(w, r, "failed")
		return
	}
	if link != "" {
		// A link round-trip makes no session and changes none; it binds only for the session's own account.
		if err := sv.bindLink(r, link, claims.Key()); err != nil {
			sv.limit.Fail(key)
			log.Printf("single sign-on link refused: client %s: %v", ip, err)
			ssoBack(w, r, "failed")
			return
		}
		sv.limit.Success(key)
		ssoBack(w, r, "linked")
		return
	}
	u, err := sv.Store.UserByOIDCKey(claims.Key())
	if err != nil {
		sv.limit.Fail(key)
		name, _ := claims.Claims["preferred_username"].(string)
		log.Printf("single sign-on refused: name %q from %s: no member is linked to this account", trimName(name), ip)
		sv.Store.Audit(0, "single sign-on refused", trimName(name), ip)
		ssoBack(w, r, "unknown")
		return
	}
	sv.limit.Success(key)
	// every key here was bound by hand to an admin (S-OIDC-8), so it counts as the admin's even if the role
	// changed since
	if !signin.SSONeedsSecondStep(true, sv.SSO.Config.ProviderTwoFactor) {
		tok, err := sv.Store.NewSessionFrom(u.ID, "web", r.UserAgent(), core.SourceSSO)
		if err != nil {
			ssoBack(w, r, "failed")
			return
		}
		sv.setCookie(w, r, tok, signin.SessionMaxAge)
		log.Printf("sign-in: %s from %s by single sign-on", u.Username, ip)
		sv.Store.Audit(u.ID, "signed in by single sign-on", "", ip)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	// S-OIDC-8: a hand-bound admin still gives this app's code, counted like the password step
	userKey := signin.LimitKey(ip, trimName(u.Username))
	if !sv.Store.TwoStepOn(u.ID) {
		log.Printf("single sign-on refused: %s from %s: two-step sign-in is off", u.Username, ip)
		ssoBack(w, r, "failed")
		return
	}
	if sv.limit.Blocked(userKey) {
		ssoBack(w, r, "blocked")
		return
	}
	sv.limit.Fail(userKey)
	tok, err := sv.ssoStep.Begin(strconv.FormatInt(u.ID, 10))
	if err != nil {
		log.Printf("single sign-on: %s: %v", u.Username, err)
		ssoBack(w, r, "failed")
		return
	}
	http.SetCookie(w, signin.SessionCookie(stepCookie, tok, sv.secureReq(r), signin.SecondStepTTL))
	log.Printf("single sign-on: %s from %s, code next", u.Username, ip)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// bindLink binds key to the account a link round-trip was started for, only when the browser's session belongs
// to that account and was made with the password (S-OIDC-8).
func (sv *Server) bindLink(r *http.Request, link, key string) error {
	u, kind, ok := sv.currentUser(r)
	if !ok || kind != "web" || bearer(r) != "" {
		return errors.New("no browser session")
	}
	if strconv.FormatInt(u.ID, 10) != link {
		return errors.New("the session belongs to another member")
	}
	if sv.Store.SessionSource(sessionToken(r)) != core.SourcePassword {
		return errors.New("the session was not made with the password")
	}
	bound, err := sv.Store.BindOIDC(u.ID, key)
	if err != nil {
		return err
	}
	if !bound {
		return errors.New("the account changed (already linked, not an admin, or two-step sign-in off)")
	}
	log.Printf("single sign-on linked to %s by hand", u.Username)
	sv.Store.Audit(u.ID, "single sign-on linked", "", sv.clientIP(r))
	return nil
}

// ssoLink starts the hand bind: the password and a current authenticator code (not a backup code), in a
// session made with the password, for an admin with two-step sign-in on and no link yet.
func (sv *Server) ssoLink(w http.ResponseWriter, r *http.Request, u *core.User) (any, error) {
	if sv.SSO == nil {
		return nil, httpErr{404, "single sign-on is off"}
	}
	var in struct{ Password, Code string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if bearer(r) != "" || sv.Store.SessionSource(sessionToken(r)) != core.SourcePassword {
		return nil, bad("sign in with your password first")
	}
	if !sv.Store.TwoStepOn(u.ID) {
		return nil, bad("turn on two-step sign-in first")
	}
	if sv.Store.OIDCKey(u.ID) != "" {
		return nil, bad("single sign-on is already linked")
	}
	if in.Code == "" {
		return nil, bad("type the code from your authenticator app")
	}
	if sv.limit.Blocked(sv.ssoKey(r)) {
		return nil, errTooMany
	}
	if err := sv.recheck(r, u, in.Password, in.Code, false); err != nil {
		return nil, err
	}
	to, err := sv.SSO.Begin(w, r, strconv.FormatInt(u.ID, 10), sv.secureReq(r))
	if err != nil {
		log.Printf("single sign-on link failed: %s, reason %s", u.Username, signin.SSOKind(err))
		return nil, httpErr{503, "the single sign-on provider cannot be reached; try again later"}
	}
	return map[string]string{"url": to}, nil
}

// ssoUnlink removes the link, with the password and a current code or a backup code.
func (sv *Server) ssoUnlink(w http.ResponseWriter, r *http.Request, u *core.User) (any, error) {
	// Open to any account that has a link, also an admin who was demoted and with single sign-on switched off:
	// the second step cannot be turned off while the link stands (S-2FA-3), so the link must be removable.
	if sv.Store.OIDCKey(u.ID) == "" {
		return nil, bad("single sign-on is not linked")
	}
	var in struct{ Password, Code string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Code == "" {
		return nil, bad("type the code from your authenticator app or a backup code")
	}
	// a backup code is enough: with the phone lost, this is the only way to the second step switch (S-2FA-3),
	// and the password plus a backup code already sign this account in
	if err := sv.recheck(r, u, in.Password, in.Code, true); err != nil {
		return nil, err
	}
	if err := sv.Store.UnbindOIDC(u.ID); err != nil {
		return nil, err
	}
	log.Printf("single sign-on unlinked from %s by hand", u.Username)
	sv.Store.Audit(u.ID, "single sign-on unlinked", "", sv.clientIP(r))
	return ok(), nil
}
