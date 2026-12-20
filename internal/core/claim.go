package core

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// First login (AoN Sign-In Spec S-SETUP-*). The household is "claimed" while its first account has a password.
// A new install has no users at all; `hhub reset-password` clears the first account's password. In both cases
// the server prints a one-time setup code to its log, and the first login needs that code.

// ErrClaimed is returned when someone tries to claim a household that already has a signed-up admin.
var ErrClaimed = errors.New("already set up")

// FirstAccount is the account that first login claims and reset-password clears: the admin named authUser
// (AUTH_USERNAME) if there is one, otherwise the admin with the lowest id. id is 0 when there is no admin.
func (s *Store) FirstAccount(authUser string) (id int64, username string, hasPassword bool) {
	var h string
	err := s.DB.QueryRow(`SELECT id, username, pass_hash FROM users WHERE role='admin' AND username=? COLLATE NOCASE`, strings.TrimSpace(authUser)).Scan(&id, &username, &h)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.DB.QueryRow(`SELECT id, username, pass_hash FROM users WHERE role='admin' ORDER BY id LIMIT 1`).Scan(&id, &username, &h)
	}
	if err != nil {
		return 0, "", false
	}
	return id, username, h != ""
}

// NeedsClaim reports whether first login is open: no users yet, or the first account has no password.
// It always reads the database (never a cached flag), so the running server notices reset-password (S-SETUP-7).
func (s *Store) NeedsClaim(authUser string) bool {
	id, _, has := s.FirstAccount(authUser)
	if id == 0 {
		return s.UserCount() == 0
	}
	return !has
}

// ClaimFirstAccount saves passHash (already checked and hashed by the caller) on the first account. On a new
// install it creates that account as an admin named authUser. It fails with ErrClaimed if the first account
// already has a password.
func (s *Store) ClaimFirstAccount(authUser, display, passHash string) (*User, error) {
	if passHash == "" {
		return nil, errors.New("no password")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, _, has := s.FirstAccount(authUser)
	switch {
	case id != 0 && has:
		return nil, ErrClaimed
	case id != 0:
		res, err := s.DB.Exec(`UPDATE users SET pass_hash=?, active=1 WHERE id=? AND pass_hash=''`, passHash, id)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, ErrClaimed
		}
		if d := strings.TrimSpace(display); d != "" {
			s.DB.Exec(`UPDATE users SET display_name=? WHERE id=?`, d, id)
		}
	case s.UserCount() != 0:
		return nil, errors.New("there is no admin account to claim")
	default:
		username := strings.TrimSpace(authUser)
		if !usernameRe.MatchString(username) {
			return nil, fmt.Errorf("AUTH_USERNAME %q is not a valid username (2-32 letters, digits, dot, dash or underscore)", username)
		}
		if strings.TrimSpace(display) == "" {
			display = username
		}
		res, err := s.DB.Exec(`INSERT INTO users(username,display_name,color,role,pass_hash,ics_token,created) VALUES(?,?,?,?,?,?,?)`,
			username, strings.TrimSpace(display), "#4f7cff", RoleAdmin, passHash, randToken(16), s.nowStr())
		if err != nil {
			return nil, err
		}
		id, _ = res.LastInsertId()
	}
	return s.GetUser(id)
}

// ResetPassword is `hhub reset-password` (S-SETUP-7): it clears the password of username (or, when username is
// empty, of the first account), turns off its two-step sign-in, makes it an active admin again and ends every
// session and token it has. The running server then prints a new setup code to its log. It returns the
// username that was reset.
func (s *Store) ResetPassword(authUser, username string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var id int64
	var name, role string
	if strings.TrimSpace(username) != "" {
		err := s.DB.QueryRow(`SELECT id, username, role FROM users WHERE username=? COLLATE NOCASE`, strings.TrimSpace(username)).Scan(&id, &name, &role)
		if err != nil {
			return "", fmt.Errorf("no user named %q", username)
		}
		if role != RoleAdmin {
			return "", fmt.Errorf("%s is not an admin: sign in as an admin and set a new password in Settings > Members", name)
		}
	} else {
		id, name, _ = s.FirstAccount(authUser)
		if id == 0 {
			return "", errors.New("there is no admin account yet: start the server and use the setup code in its log")
		}
	}
	if _, err := s.DB.Exec(`UPDATE users SET pass_hash='', active=1, totp_on=0, totp_secret='', recovery='' WHERE id=?`, id); err != nil {
		return "", err
	}
	if _, err := s.DB.Exec(`DELETE FROM sessions WHERE user_id=?`, id); err != nil {
		return "", err
	}
	s.Audit(0, "password cleared by reset-password", name, "")
	return name, nil
}
