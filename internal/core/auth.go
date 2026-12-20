package core

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"

	"hhub/internal/signin"
)

// Roles. A kid sees the calendar and their own notifications, never the finances.
const (
	RoleAdmin = "admin"
	RoleAdult = "adult"
	RoleKid   = "kid"
)

// User is a household member.
type User struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Color       string `json:"color"`
	Role        string `json:"role"`
	Email       string `json:"email"`
	Phone       string `json:"phone"`
	SMSGateway  string `json:"sms_gateway"`
	NtfyTopic   string `json:"ntfy_topic"`
	WebhookURL  string `json:"webhook_url"`
	Channels    string `json:"channels"`
	Active      bool   `json:"active"`
	QuietStart  int    `json:"quiet_start"` // hour 0-23, -1 = no quiet hours
	QuietEnd    int    `json:"quiet_end"`
	DigestHour  int    `json:"digest_hour"` // daily summary hour, -1 = off
}

// HasChannel reports whether the user turned on a delivery channel.
func (u *User) HasChannel(c string) bool {
	for _, x := range strings.Split(u.Channels, ",") {
		if strings.TrimSpace(x) == c {
			return true
		}
	}
	return false
}

// CanFinance reports whether the user may see money pages.
func (u *User) CanFinance() bool { return u.Role == RoleAdmin || u.Role == RoleAdult }

var (
	ErrNotFound  = errors.New("not found")
	ErrBadLogin  = errors.New("wrong username or password")
	ErrForbidden = errors.New("not allowed")
	usernameRe   = regexp.MustCompile(`^[A-Za-z0-9._-]{2,32}$`)
)

const userCols = `id,username,display_name,color,role,email,phone,sms_gateway,ntfy_topic,webhook_url,channels,active,quiet_start,quiet_end,digest_hour`

func scanUser(r interface{ Scan(...any) error }) (*User, error) {
	u := &User{}
	var act int
	err := r.Scan(&u.ID, &u.Username, &u.DisplayName, &u.Color, &u.Role, &u.Email, &u.Phone, &u.SMSGateway, &u.NtfyTopic, &u.WebhookURL, &u.Channels, &act, &u.QuietStart, &u.QuietEnd, &u.DigestHour)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	u.Active = act == 1
	return u, err
}

// UserCount returns how many users exist (0 = first-run setup needed).
func (s *Store) UserCount() int {
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	return n
}

// CreateUser adds a member. The password must meet the AoN Sign-In policy (S-PASS-4: 12 to 256 characters).
func (s *Store) CreateUser(username, display, password, role, color string) (*User, error) {
	username = strings.TrimSpace(username)
	if !usernameRe.MatchString(username) {
		return nil, errors.New("username: 2-32 letters, digits, dot, dash or underscore")
	}
	if err := signin.CheckPolicy(password); err != nil {
		return nil, errors.New("password: " + err.Error())
	}
	if role != RoleAdmin && role != RoleAdult && role != RoleKid {
		role = RoleAdult
	}
	if strings.TrimSpace(display) == "" {
		display = username
	}
	if color == "" {
		color = "#4f7cff"
	}
	h, err := signin.Hash(password)
	if err != nil {
		return nil, err
	}
	res, err := s.DB.Exec(`INSERT INTO users(username,display_name,color,role,pass_hash,ics_token,created) VALUES(?,?,?,?,?,?,?)`,
		username, display, color, role, h, randToken(16), s.nowStr())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, errors.New("that username is taken")
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.GetUser(id)
}

// GetUser loads one user.
func (s *Store) GetUser(id int64) (*User, error) {
	return scanUser(s.DB.QueryRow(`SELECT `+userCols+` FROM users WHERE id=?`, id))
}

// ListUsers returns every member.
func (s *Store) ListUsers() ([]*User, error) {
	rows, err := s.DB.Query(`SELECT ` + userCols + ` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UpdateProfile saves a user's own editable fields.
func (s *Store) UpdateProfile(u *User) error {
	if strings.TrimSpace(u.DisplayName) == "" {
		return errors.New("name is required")
	}
	clamp := func(h int) int {
		if h < 0 || h > 23 {
			return -1
		}
		return h
	}
	_, err := s.DB.Exec(`UPDATE users SET display_name=?,color=?,email=?,phone=?,sms_gateway=?,ntfy_topic=?,webhook_url=?,channels=?,quiet_start=?,quiet_end=?,digest_hour=? WHERE id=?`,
		strings.TrimSpace(u.DisplayName), u.Color, strings.TrimSpace(u.Email), strings.TrimSpace(u.Phone), strings.TrimSpace(u.SMSGateway),
		strings.TrimSpace(u.NtfyTopic), strings.TrimSpace(u.WebhookURL), u.Channels, clamp(u.QuietStart), clamp(u.QuietEnd), clamp(u.DigestHour), u.ID)
	return err
}

// SetRole changes role/active (admin only). The last active admin cannot be demoted or disabled.
func (s *Store) SetRole(id int64, role string, active bool) error {
	if role != RoleAdmin && role != RoleAdult && role != RoleKid {
		return errors.New("bad role")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if role != RoleAdmin || !active {
		var n int
		s.DB.QueryRow(`SELECT COUNT(*) FROM users WHERE role='admin' AND active=1 AND id<>?`, id).Scan(&n)
		if n == 0 {
			return errors.New("keep at least one active admin")
		}
	}
	_, err := s.DB.Exec(`UPDATE users SET role=?, active=? WHERE id=?`, role, b2i(active), id)
	if err == nil && !active {
		s.DB.Exec(`DELETE FROM sessions WHERE user_id=?`, id)
	}
	return err
}

// SetPassword replaces a password. It does not end sessions: the caller ends the user's other browser
// sessions with EndOtherSessions (S-SESS-4).
func (s *Store) SetPassword(id int64, password string) error {
	if err := signin.CheckPolicy(password); err != nil {
		return errors.New("password: " + err.Error())
	}
	h, err := signin.Hash(password)
	if err != nil {
		return err
	}
	_, err = s.DB.Exec(`UPDATE users SET pass_hash=? WHERE id=?`, h, id)
	return err
}

// verifyStored checks password against a stored hash in any format the sign-in module reads (bcrypt from
// Household Hub before 1.17, argon2id since). After a match on an older format it saves an argon2id hash
// (S-PASS-2, S-PASS-3). An empty hash (password cleared by reset-password) never matches.
func (s *Store) verifyStored(id int64, stored, password string) bool {
	if stored == "" {
		signin.VerifyDummy(password) // same timing as a real check (S-PASS-5)
		return false
	}
	ok, rehash := signin.Verify(password, stored)
	if ok && rehash {
		if h, err := signin.Hash(password); err == nil {
			// only if nobody changed the password meanwhile
			s.DB.Exec(`UPDATE users SET pass_hash=? WHERE id=? AND pass_hash=?`, h, id, stored)
		}
	}
	return ok
}

// CheckPassword verifies a user's current password.
func (s *Store) CheckPassword(id int64, password string) bool {
	var h string
	if s.DB.QueryRow(`SELECT pass_hash FROM users WHERE id=?`, id).Scan(&h) != nil {
		signin.VerifyDummy(password)
		return false
	}
	return s.verifyStored(id, h, password)
}

// Login checks credentials and returns the user.
func (s *Store) Login(username, password string) (*User, error) {
	var id int64
	var h string
	var act int
	err := s.DB.QueryRow(`SELECT id, pass_hash, active FROM users WHERE username=?`, strings.TrimSpace(username)).Scan(&id, &h, &act)
	if err != nil {
		signin.VerifyDummy(password) // same timing as a real user (S-PASS-5)
		return nil, ErrBadLogin
	}
	if !s.verifyStored(id, h, password) || act != 1 {
		return nil, ErrBadLogin
	}
	return s.GetUser(id)
}

func randToken(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// hashToken is what is stored instead of a token: SHA-256 in hex (S-SESS-3). Tokens made before 1.17 (64 hex
// characters) hash the same way, so they keep working.
func hashToken(t string) string { return signin.HashToken(t) }

// NewSession creates a login token. kind is "web" (cookie, 30 days), "device" (Windows notifier, 1 year) or
// "agent" (assistant key, 1 year). Browser sessions are 32 random bytes in base64url (S-SESS-1); device and
// assistant tokens carry the "hh_" prefix (S-TOK-1).
func (s *Store) NewSession(userID int64, kind, label string) (string, error) {
	return s.NewSessionFrom(userID, kind, label, SourcePassword)
}

// How a browser session was made: after a password (and code), or by single sign-on. Binding a single sign-on
// key by hand needs a session made with the password (S-OIDC-8).
const (
	SourcePassword = "password"
	SourceSSO      = "sso"
)

// NewSessionFrom is NewSession that also records how the session was made.
func (s *Store) NewSessionFrom(userID int64, kind, label, source string) (string, error) {
	t := signin.NewToken("")
	life := signin.SessionMaxAge
	if kind == "device" || kind == "agent" {
		t = signin.NewToken("hh_")
		life = 365 * 24 * time.Hour
	}
	now := s.Now()
	_, err := s.DB.Exec(`INSERT INTO sessions(token_hash,user_id,kind,label,created,expires,last_seen,source) VALUES(?,?,?,?,?,?,?,?)`,
		hashToken(t), userID, kind, label, now.Format(time.RFC3339), now.Add(life).Format(time.RFC3339), now.Format(time.RFC3339), source)
	return t, err
}

// SessionSource tells how a session was made ("" for an unknown token).
func (s *Store) SessionSource(token string) string {
	var src string
	s.DB.QueryRow(`SELECT source FROM sessions WHERE token_hash=?`, hashToken(token)).Scan(&src)
	return src
}

// SessionUser resolves a token to its active user.
func (s *Store) SessionUser(token string) (*User, string, error) {
	if token == "" {
		return nil, "", ErrNotFound
	}
	var uid int64
	var kind, exp string
	err := s.DB.QueryRow(`SELECT user_id, kind, expires FROM sessions WHERE token_hash=?`, hashToken(token)).Scan(&uid, &kind, &exp)
	if err != nil {
		return nil, "", ErrNotFound
	}
	if t, _ := time.Parse(time.RFC3339, exp); s.Now().After(t) {
		s.DB.Exec(`DELETE FROM sessions WHERE token_hash=?`, hashToken(token))
		return nil, "", ErrNotFound
	}
	u, err := s.GetUser(uid)
	if err != nil || !u.Active {
		return nil, "", ErrNotFound
	}
	s.DB.Exec(`UPDATE sessions SET last_seen=? WHERE token_hash=?`, s.nowStr(), hashToken(token))
	return u, kind, nil
}

// EndSession deletes one token.
func (s *Store) EndSession(token string) {
	s.DB.Exec(`DELETE FROM sessions WHERE token_hash=?`, hashToken(token))
}

// EndOtherSessions ends a user's browser sessions except the one with keepToken ("" ends them all). It runs
// after a password change (S-SESS-4). Windows notifier and assistant tokens stay: they are listed in the
// profile and revoked there (S-TOK-1).
func (s *Store) EndOtherSessions(userID int64, keepToken string) error {
	_, err := s.DB.Exec(`DELETE FROM sessions WHERE user_id=? AND kind='web' AND token_hash<>?`, userID, hashToken(keepToken))
	return err
}

// Device is a registered notifier (a Windows PC) shown so the user can revoke it.
type Device struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Created  string `json:"created"`
	LastSeen string `json:"last_seen"`
}

// ListDevices lists a user's device tokens (id = first 12 chars of the hash).
func (s *Store) ListDevices(userID int64) ([]Device, error) { return s.listTokens(userID, "device") }

// ListAgentTokens lists a user's assistant tokens (at most one).
func (s *Store) ListAgentTokens(userID int64) ([]Device, error) { return s.listTokens(userID, "agent") }

func (s *Store) listTokens(userID int64, kind string) ([]Device, error) {
	rows, err := s.DB.Query(`SELECT token_hash,label,created,last_seen FROM sessions WHERE user_id=? AND kind=? ORDER BY created`, userID, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Device{}
	for rows.Next() {
		var d Device
		var h string
		rows.Scan(&h, &d.Label, &d.Created, &d.LastSeen)
		d.ID = h[:12]
		out = append(out, d)
	}
	return out, nil
}

// RevokeDevice removes a device or assistant token by its short id.
func (s *Store) RevokeDevice(userID int64, id string) error {
	_, err := s.DB.Exec(`DELETE FROM sessions WHERE user_id=? AND kind IN ('device','agent') AND substr(token_hash,1,12)=?`, userID, id)
	return err
}

// ICSToken returns (and optionally rotates) the user's private calendar-feed token.
func (s *Store) ICSToken(userID int64, rotate bool) string {
	if rotate {
		s.DB.Exec(`UPDATE users SET ics_token=? WHERE id=?`, randToken(16), userID)
	}
	var t string
	s.DB.QueryRow(`SELECT ics_token FROM users WHERE id=?`, userID).Scan(&t)
	return t
}

// UserByICSToken resolves a feed token.
func (s *Store) UserByICSToken(t string) (*User, error) {
	if len(t) < 16 {
		return nil, ErrNotFound
	}
	u, err := scanUser(s.DB.QueryRow(`SELECT `+userCols+` FROM users WHERE ics_token=?`, t))
	if err != nil || !u.Active {
		return nil, ErrNotFound
	}
	return u, nil
}
