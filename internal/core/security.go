package core

// ---------- change log ----------

// AuditEntry is one line of the change log (who did what, never the data itself).
type AuditEntry struct {
	ID     int64  `json:"id"`
	At     string `json:"at"`
	UserID *int64 `json:"user_id"`
	Action string `json:"action"`
	Item   string `json:"item"`
	IP     string `json:"ip"`
}

// Audit records an action. userID 0 = unknown (a failed sign-in).
func (s *Store) Audit(userID int64, action, item, ip string) {
	var u any
	if userID != 0 {
		u = userID
	}
	s.DB.Exec(`INSERT INTO audit_log(at,user_id,action,item,ip) VALUES(?,?,?,?,?)`, s.nowStr(), u, trunc(action, 120), trunc(item, 200), trunc(ip, 60))
}

// ListAudit returns the newest entries (before = id for paging, 0 = newest).
func (s *Store) ListAudit(before int64, limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	q, args := `SELECT id,at,user_id,action,item,ip FROM audit_log`, []any{}
	if before > 0 {
		q += ` WHERE id<?`
		args = append(args, before)
	}
	rows, err := s.DB.Query(q+` ORDER BY id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var u nullInt
		rows.Scan(&e.ID, &e.At, &u, &e.Action, &e.Item, &e.IP)
		e.UserID = u.ptr()
		out = append(out, e)
	}
	return out, nil
}

type nullInt struct {
	v  int64
	ok bool
}

func (n *nullInt) Scan(src any) error {
	switch x := src.(type) {
	case int64:
		n.v, n.ok = x, true
	case nil:
		n.ok = false
	}
	return nil
}

func (n nullInt) ptr() *int64 {
	if !n.ok {
		return nil
	}
	v := n.v
	return &v
}
