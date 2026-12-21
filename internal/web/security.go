package web

import (
	"errors"
	"log"
	"net/http"
	"strconv"

	"hhub/internal/core"
	"hhub/internal/signin"
)

// stepCookie carries the pending second step between the password and the code (S-2FA-5). It is HttpOnly and
// lasts as long as the step (5 minutes).
const stepCookie = "hhub_step"

// routesSecurity: two-step sign-in, single sign-on and the change log.
func (sv *Server) routesSecurity() {
	m := sv.mux
	user := func(p string, h handler) { m.HandleFunc(p, sv.auth(h, "")) }
	adm := func(p string, h handler) { m.HandleFunc(p, sv.auth(h, "admin")) }

	m.HandleFunc("POST /api/login/code", sv.loginCode)
	m.HandleFunc("POST /api/login/cancel", sv.loginCancel)

	user("GET /api/me/2fa", func(w http.ResponseWriter, r *http.Request, u *core.User) (any, error) {
		cur, old := sv.Store.BackupLeft(u.ID)
		out := map[string]any{"on": sv.Store.TwoStepOn(u.ID), "backup_left": cur, "older_codes_left": old, "sso": sv.SSO != nil}
		linked := sv.Store.OIDCKey(u.ID) != ""
		if (sv.SSO != nil && u.Role == core.RoleAdmin) || linked {
			// a linked account always gets the unlink form, also after a demotion or with single sign-on off:
			// the second step cannot be turned off while the link stands (S-2FA-3)
			out["sso_linked"] = linked
			out["sso_can_link"] = true
		}
		return out, nil
	})
	user("POST /api/me/2fa/start", func(w http.ResponseWriter, r *http.Request, u *core.User) (any, error) {
		if sv.Store.TwoStepOn(u.ID) {
			return nil, bad("two-step sign-in is already on")
		}
		return sv.Store.StartTwoStep(u)
	})
	user("POST /api/me/2fa/enable", func(w http.ResponseWriter, r *http.Request, u *core.User) (any, error) {
		var in struct{ Code string }
		if err := readJSON(r, &in); err != nil {
			return nil, err
		}
		codes, err := sv.Store.EnableTwoStep(u, in.Code)
		if err != nil {
			return nil, err
		}
		// S-SESS-4 in spirit: other browsers signed in with only the password end
		sv.Store.EndOtherSessions(u.ID, sessionToken(r))
		return map[string]any{"backup_codes": codes}, nil
	})
	// Turning it off needs the password and a current code or a backup code (S-2FA-3).
	user("POST /api/me/2fa/disable", func(w http.ResponseWriter, r *http.Request, u *core.User) (any, error) {
		var in struct{ Password, Code string }
		if err := readJSON(r, &in); err != nil {
			return nil, err
		}
		if sv.Store.OIDCKey(u.ID) != "" { // S-2FA-3: before the code is checked, so a refusal does not use it up
			return nil, bad(core.ErrSSOLinked.Error())
		}
		if err := sv.recheck(r, u, in.Password, in.Code, true); err != nil {
			return nil, err
		}
		return ok(), sv.Store.DisableTwoStep(u.ID, u.ID)
	})
	// A new set of backup codes needs the password and a current authenticator code (S-2FA-4).
	user("POST /api/me/2fa/backup", func(w http.ResponseWriter, r *http.Request, u *core.User) (any, error) {
		var in struct{ Password, Code string }
		if err := readJSON(r, &in); err != nil {
			return nil, err
		}
		if err := sv.recheck(r, u, in.Password, "", false); err != nil {
			return nil, err
		}
		codes, err := sv.Store.NewBackupCodes(u, in.Code)
		if err != nil {
			sv.limit.Fail(signin.LimitKey(sv.clientIP(r), trimName(u.Username)))
			return nil, bad(err.Error())
		}
		return map[string]any{"backup_codes": codes}, nil
	})

	m.HandleFunc("GET /auth/oidc/start", sv.ssoStart)
	m.HandleFunc("GET /auth/oidc/callback", sv.ssoCallback)
	adm("POST /api/me/sso/link", sv.ssoLink)
	user("POST /api/me/sso/unlink", sv.ssoUnlink)

	adm("GET /api/audit", func(w http.ResponseWriter, r *http.Request, u *core.User) (any, error) {
		before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		return sv.Store.ListAudit(before, 200)
	})
}

var errTooMany = httpErr{429, "too many failed tries; wait 15 minutes"}

// recheck asks a signed-in member for the password again, and with code also a current code (a backup code
// too when withBackup). Wrong answers count in the sign-in limiter (S-RATE-1).
func (sv *Server) recheck(r *http.Request, u *core.User, password, code string, withBackup bool) error {
	key := signin.LimitKey(sv.clientIP(r), trimName(u.Username))
	if sv.limit.Blocked(key) {
		return errTooMany
	}
	if !sv.Store.CheckPassword(u.ID, password) {
		sv.limit.Fail(key)
		return bad("password is wrong")
	}
	if code == "" && !withBackup {
		return nil
	}
	if !sv.Store.TwoStepOn(u.ID) {
		return bad("two-step sign-in is off")
	}
	if !sv.Store.CheckSecondStep(u.ID, code, withBackup) {
		sv.limit.Fail(key)
		return bad("that code is not right")
	}
	return nil
}

// beginStep starts a pending second step for u and sets its cookie. It answers the request itself when that
// fails.
func (sv *Server) beginStep(w http.ResponseWriter, r *http.Request, st *signin.SecondStep, u *core.User) bool {
	tok, err := st.Begin(strconv.FormatInt(u.ID, 10))
	if err != nil {
		log.Printf("sign-in: %s: %v", u.Username, err)
		writeJSON(w, 503, map[string]string{"error": "too many sign-ins are waiting; try again in a few minutes"})
		return false
	}
	http.SetCookie(w, signin.SessionCookie(stepCookie, tok, sv.secureReq(r), signin.SecondStepTTL))
	return true
}

// pendingStep finds the request's pending second step: which store it is in and how the session will be made.
func (sv *Server) pendingStep(r *http.Request) (*signin.SecondStep, string, bool) {
	c, err := r.Cookie(stepCookie)
	if err != nil || c.Value == "" {
		return nil, "", false
	}
	if _, ok := sv.step.Peek(c.Value); ok {
		return sv.step, core.SourcePassword, true
	}
	if _, ok := sv.ssoStep.Peek(c.Value); ok {
		return sv.ssoStep, core.SourceSSO, true
	}
	return nil, "", false
}

func (sv *Server) endStepCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, signin.SessionCookie(stepCookie, "", sv.secureReq(r), 0))
}

// loginCode is the second step: an authenticator code or a backup code for the pending step (S-2FA-5). Wrong
// codes count in the limiter under the member's name; after 5 the step ends and the password is needed again.
func (sv *Server) loginCode(w http.ResponseWriter, r *http.Request) {
	if !sv.writeAllowed(r) {
		refuseCrossSite(w)
		return
	}
	ip := sv.clientIP(r)
	st, source, found := sv.pendingStep(r)
	if !found {
		sv.endStepCookie(w, r)
		writeJSON(w, 401, map[string]string{"error": "that took too long: sign in again"})
		return
	}
	c, _ := r.Cookie(stepCookie)
	uidStr, _ := st.Peek(c.Value)
	uid, _ := strconv.ParseInt(uidStr, 10, 64)
	u, err := sv.Store.GetUser(uid)
	if err != nil || !u.Active {
		st.End(c.Value)
		sv.endStepCookie(w, r)
		writeJSON(w, 401, map[string]string{"error": "sign in again"})
		return
	}
	key := signin.LimitKey(ip, trimName(u.Username))
	if sv.limit.Blocked(key) {
		writeJSON(w, 429, map[string]string{"error": "too many failed sign-ins; wait 15 minutes"})
		return
	}
	var in struct{ Code string }
	if err := readJSON(r, &in); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	_, good, err := st.Check(c.Value, func(string) (bool, error) {
		return sv.Store.CheckSecondStep(u.ID, in.Code, true), nil
	})
	switch {
	case errors.Is(err, signin.ErrStepBusy):
		writeJSON(w, 409, map[string]string{"error": "a code is being checked; try again"})
		return
	case errors.Is(err, signin.ErrStepEnded):
		sv.endStepCookie(w, r)
		writeJSON(w, 401, map[string]string{"error": "that took too long: sign in again"})
		return
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": "the code could not be checked"})
		return
	case !good:
		sv.limit.Fail(key)
		log.Printf("sign-in failed: %s from %s: wrong code", u.Username, ip)
		sv.Store.Audit(u.ID, "wrong sign-in code", "", ip)
		if _, live := st.Peek(c.Value); !live {
			sv.endStepCookie(w, r)
			writeJSON(w, 401, map[string]string{"error": "wrong code; sign in again"})
			return
		}
		writeJSON(w, 401, map[string]string{"error": "wrong code"})
		return
	}
	sv.limit.Success(key)
	sv.endStepCookie(w, r)
	sv.finishLogin(w, r, u, ip, source)
}

// loginCancel ends a pending second step ("Back" on the code page).
func (sv *Server) loginCancel(w http.ResponseWriter, r *http.Request) {
	if !sv.writeAllowed(r) {
		refuseCrossSite(w)
		return
	}
	if c, err := r.Cookie(stepCookie); err == nil {
		sv.step.End(c.Value)
		sv.ssoStep.End(c.Value)
	}
	sv.endStepCookie(w, r)
	writeJSON(w, 200, ok())
}
