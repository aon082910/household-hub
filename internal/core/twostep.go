package core

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"log"
	"strings"

	"golang.org/x/crypto/bcrypt"
	"hhub/internal/signin"
	"rsc.io/qr"
)

// ---------- two-step sign-in (AoN Sign-In section 12, S-2FA-1 to S-2FA-7) ----------
//
// The authenticator code is RFC 6238 TOTP from the sign-in module. The step of the last accepted code is saved
// in the same write that accepts the code, so a code works once (S-2FA-1). Backup codes are 10 codes of 80
// bits stored as SHA-256 (S-2FA-4). Household Hub before 1.18 made 8 "recovery" codes stored with bcrypt:
// those keep working until each is used or a new set is made, and the app asks for a new set.

var (
	ErrWrongCode  = errors.New("that code is not right; check the time on your phone and try the newest code")
	ErrTwoStepOn  = errors.New("two-step sign-in is already on")
	ErrTwoStepOff = errors.New("two-step sign-in is off")
)

// TwoStepSetup is what the user scans or types into an authenticator app. It is shown once.
type TwoStepSetup struct {
	Secret string `json:"secret"`
	URI    string `json:"uri"`
	QR     string `json:"qr"` // data: URL of a PNG
}

func (s *Store) issuer() string {
	if n := strings.TrimSpace(s.Setting("household_name")); n != "" {
		return n
	}
	return "Household Hub"
}

// StartTwoStep makes a new secret (not active until confirmed with a code, S-2FA-2).
func (s *Store) StartTwoStep(u *User) (*TwoStepSetup, error) {
	sec := signin.NewTOTPSecret()
	sealed, err := s.seal(u.ID, sec)
	if err != nil {
		return nil, err
	}
	res, err := s.DB.Exec(`UPDATE users SET totp_secret=? WHERE id=? AND totp_on=0`, sealed, u.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrTwoStepOn
	}
	uri := signin.TOTPURI(s.issuer(), u.Username, sec)
	return &TwoStepSetup{Secret: sec, URI: uri, QR: qrDataURL(uri)}, nil
}

func qrDataURL(uri string) string {
	code, err := qr.Encode(uri, qr.M)
	if err != nil {
		return ""
	}
	// draw the modules ourselves: 6 px each, 4-module white border
	const px, quiet = 6, 4
	side := (code.Size + 2*quiet) * px
	img := image.NewGray(image.Rect(0, 0, side, side))
	for i := range img.Pix {
		img.Pix[i] = 255
	}
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if !code.Black(x, y) {
				continue
			}
			for dy := 0; dy < px; dy++ {
				for dx := 0; dx < px; dx++ {
					img.Pix[((y+quiet)*px+dy)*img.Stride+(x+quiet)*px+dx] = 0
				}
			}
		}
	}
	var b bytes.Buffer
	if png.Encode(&b, img) != nil {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes())
}

// EnableTwoStep turns two-step sign-in on after a working code from the new secret and returns 10 backup
// codes, shown once. That code's step becomes the last used step.
func (s *Store) EnableTwoStep(u *User, code string) ([]string, error) {
	var stored string
	var on int
	if err := s.DB.QueryRow(`SELECT totp_secret,totp_on FROM users WHERE id=?`, u.ID).Scan(&stored, &on); err != nil {
		return nil, err
	}
	if on == 1 {
		return nil, ErrTwoStepOn
	}
	sec, _, err := s.open(u.ID, stored)
	if err != nil {
		return nil, err
	}
	if sec == "" {
		return nil, errors.New("start again: no authenticator key is waiting")
	}
	step, ok := signin.TOTPVerify(sec, code, 0, s.Now())
	if !ok {
		return nil, ErrWrongCode
	}
	codes, hashes := signin.NewBackupCodes()
	hj, _ := json.Marshal(hashes)
	res, err := s.DB.Exec(`UPDATE users SET totp_on=1, totp_step=?, backup_codes=?, recovery='' WHERE id=? AND totp_on=0 AND totp_secret=?`,
		step, string(hj), u.ID, stored)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, errors.New("start again: the authenticator key changed")
	}
	log.Printf("two-step sign-in turned on for %s", u.Username)
	s.Audit(u.ID, "two-step sign-in turned on", "", "")
	return codes, nil
}

// ErrSSOLinked means the second step cannot be turned off while a single sign-on key is bound to the account
// (S-2FA-3): the hand bind requires it, so the link is removed first.
var ErrSSOLinked = errors.New("Remove the single sign-on link first.")

// DisableTwoStep turns it off: the member with their password and a code (checked by the caller), or an admin
// for another member. It also removes the secret and the backup codes. It refuses while a single sign-on key
// is bound, for the member and for an admin alike (S-2FA-3, S-OIDC-8): UnbindOIDC first. `hhub reset-password`
// removes both.
func (s *Store) DisableTwoStep(userID, byID int64) error {
	res, err := s.DB.Exec(`UPDATE users SET totp_on=0, totp_secret='', totp_step=0, backup_codes='', recovery='' WHERE id=? AND oidc_key IS NULL`, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		if s.OIDCKey(userID) != "" {
			return ErrSSOLinked
		}
		return ErrNotFound
	}
	who := fmt.Sprint("user ", userID)
	log.Printf("two-step sign-in turned off for %s (by user %d)", who, byID)
	s.Audit(byID, "two-step sign-in turned off", who, "")
	return nil
}

// TwoStepOn reports whether a user must give a code.
func (s *Store) TwoStepOn(userID int64) bool {
	var on int
	s.DB.QueryRow(`SELECT totp_on FROM users WHERE id=?`, userID).Scan(&on)
	return on == 1
}

// BackupLeft returns how many backup codes a user has: the current kind and older recovery codes.
func (s *Store) BackupLeft(userID int64) (current, older int) {
	var bj, rec string
	s.DB.QueryRow(`SELECT backup_codes, recovery FROM users WHERE id=?`, userID).Scan(&bj, &rec)
	return len(backupHashes(bj)), len(strings.Fields(rec))
}

func backupHashes(j string) []string {
	var hs []string
	if j != "" {
		json.Unmarshal([]byte(j), &hs)
	}
	return hs
}

// CheckSecondStep accepts a current authenticator code, or with withBackup also a backup code (which is then
// used up). Each acceptance is a compare-and-swap, so of two checks racing with one code, one wins (S-2FA-1).
func (s *Store) CheckSecondStep(userID int64, code string, withBackup bool) bool {
	var stored, bj, rec, name string
	var last int64
	err := s.DB.QueryRow(`SELECT totp_secret, totp_step, backup_codes, recovery, username FROM users WHERE id=? AND totp_on=1`, userID).
		Scan(&stored, &last, &bj, &rec, &name)
	if err != nil {
		return false
	}
	sec, legacy, oerr := s.open(userID, stored)
	if oerr != nil {
		log.Printf("two-step sign-in for %s: %v", name, oerr)
	}
	if sec != "" {
		if step, ok := signin.TOTPVerify(sec, code, last, s.Now()); ok {
			res, err := s.DB.Exec(`UPDATE users SET totp_step=? WHERE id=? AND totp_on=1 AND totp_step<?`, step, userID, step)
			if err != nil {
				return false
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return false // another check used this step first
			}
			if legacy {
				s.resealLegacy(userID, sec)
			}
			return true
		}
	}
	if !withBackup {
		return false
	}
	if hs := backupHashes(bj); len(hs) > 0 {
		if rest, ok := signin.UseBackupCode(code, hs); ok {
			rj, _ := json.Marshal(rest)
			if len(rest) == 0 {
				rj = []byte("[]")
			}
			res, err := s.DB.Exec(`UPDATE users SET backup_codes=? WHERE id=? AND backup_codes=?`, string(rj), userID, bj)
			if err != nil {
				return false
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return false
			}
			cur, old := len(rest), len(strings.Fields(rec))
			log.Printf("backup code used by %s: %d left", name, cur+old)
			s.Audit(userID, "signed in with a backup code", fmt.Sprintf("%d left", cur+old), "")
			return true
		}
	}
	return s.useOlderCode(userID, name, code, rec)
}

// useOlderCode checks a recovery code from before 1.18 (XXXXX-XXXXX, bcrypt) and removes it on use.
func (s *Store) useOlderCode(userID int64, name, code, rec string) bool {
	hs := strings.Fields(rec)
	if len(hs) == 0 {
		return false
	}
	c := strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(code)))
	if len(c) != 10 || strings.Trim(c, "0123456789ABCDEF") != "" {
		return false
	}
	c = c[:5] + "-" + c[5:]
	hit := -1
	for i, h := range hs { // every hash is checked, so the time does not tell which one matched
		if bcrypt.CompareHashAndPassword([]byte(h), []byte(c)) == nil && hit < 0 {
			hit = i
		}
	}
	if hit < 0 {
		return false
	}
	rest := append(append([]string{}, hs[:hit]...), hs[hit+1:]...)
	res, err := s.DB.Exec(`UPDATE users SET recovery=? WHERE id=? AND recovery=?`, strings.Join(rest, " "), userID, rec)
	if err != nil {
		return false
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false
	}
	log.Printf("older recovery code used by %s: %d of that kind left", name, len(rest))
	s.Audit(userID, "signed in with a recovery code", fmt.Sprintf("%d older codes left", len(rest)), "")
	return true
}

// NewBackupCodes replaces a member's backup codes (and any older recovery codes) with a new set of 10. The
// caller has checked the password; code must be a current authenticator code.
func (s *Store) NewBackupCodes(u *User, code string) ([]string, error) {
	if !s.TwoStepOn(u.ID) {
		return nil, ErrTwoStepOff
	}
	if !s.CheckSecondStep(u.ID, code, false) {
		return nil, ErrWrongCode
	}
	codes, hashes := signin.NewBackupCodes()
	hj, _ := json.Marshal(hashes)
	if _, err := s.DB.Exec(`UPDATE users SET backup_codes=?, recovery='' WHERE id=? AND totp_on=1`, string(hj), u.ID); err != nil {
		return nil, err
	}
	log.Printf("new backup codes made for %s", u.Username)
	s.Audit(u.ID, "new backup codes made", "", "")
	return codes, nil
}

// ---------- single sign-on key (AoN Sign-In S-OIDC-7, S-OIDC-8) ----------

// ErrKeyTaken means another account already has that single sign-on key.
var ErrKeyTaken = errors.New("that single sign-on account is already linked to another member")

// OIDCKey returns the single sign-on key bound to a user ("" for none).
func (s *Store) OIDCKey(userID int64) string {
	var k sql.NullString
	s.DB.QueryRow(`SELECT oidc_key FROM users WHERE id=?`, userID).Scan(&k)
	return k.String
}

// BindOIDC binds key to an admin with the second step on and no key yet (compare-and-swap). It reports
// false when the account changed meanwhile.
func (s *Store) BindOIDC(userID int64, key string) (bool, error) {
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM users WHERE oidc_key=?`, key).Scan(&n)
	if n > 0 {
		return false, ErrKeyTaken
	}
	res, err := s.DB.Exec(`UPDATE users SET oidc_key=? WHERE id=? AND oidc_key IS NULL AND role='admin' AND active=1 AND totp_on=1`, key, userID)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return false, ErrKeyTaken
		}
		return false, err
	}
	n64, _ := res.RowsAffected()
	return n64 == 1, nil
}

// UnbindOIDC removes a user's single sign-on key.
func (s *Store) UnbindOIDC(userID int64) error {
	_, err := s.DB.Exec(`UPDATE users SET oidc_key=NULL WHERE id=?`, userID)
	return err
}

// UserByOIDCKey finds the active account a key is bound to.
func (s *Store) UserByOIDCKey(key string) (*User, error) {
	if key == "" {
		return nil, ErrNotFound
	}
	u, err := scanUser(s.DB.QueryRow(`SELECT `+userCols+` FROM users WHERE oidc_key=?`, key))
	if err != nil {
		return nil, err
	}
	if !u.Active {
		return nil, ErrNotFound
	}
	return u, nil
}
