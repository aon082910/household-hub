package core

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// visible is the SQL filter for rows a user may see: shared rows plus their own private ones.
const visible = `(private=0 OR owner_id=?)`

// Account is a bank account, card or cash pot.
type Account struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Type         string `json:"type"`
	OpeningCents int64  `json:"opening_cents"`
	BalanceCents int64  `json:"balance_cents"`
	OwnerID      int64  `json:"owner_id"`
	Private      bool   `json:"private"`
	Archived     bool   `json:"archived"`
	Notes        string `json:"notes"`
	LowBalance   *int64 `json:"low_balance_cents"` // warn when the forecast drops below this (nil = off)
	Business     bool   `json:"business"`          // imports into this account are marked business
	APRBps       int64  `json:"apr_bps"`           // yearly interest, 1999 = 19.99% (cards and loans)
	MinPayment   int64  `json:"min_payment_cents"` // monthly minimum payment (cards and loans)
}

// Category groups transactions; expense categories can carry a monthly budget.
type Category struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	BudgetCents int64  `json:"budget_cents"`
	Color       string `json:"color"`
	TaxLine     string `json:"tax_line"` // Schedule C line, for the business tax report
	Rollover    bool   `json:"rollover"` // unspent budget carries into the next month
	RollFrom    string `json:"rollover_from"`
}

// Transaction is money in (positive) or out (negative).
type Transaction struct {
	ID          int64  `json:"id"`
	Date        string `json:"date"`
	AmountCents int64  `json:"amount_cents"`
	AccountID   *int64 `json:"account_id"`
	CategoryID  *int64 `json:"category_id"`
	Payee       string `json:"payee"`
	Notes       string `json:"notes"`
	UserID      int64  `json:"user_id"`
	Private     bool   `json:"private"`
	BillID      *int64 `json:"bill_id"`
	ExternalID  string `json:"external_id"` // bank or PayPal transaction id (dedupe key)
	Source      string `json:"source"`      // manual, import, email, autopay
	Transfer    bool   `json:"transfer"`    // money moved between own accounts: left out of income, spending and budgets
	Business    bool   `json:"business"`    // business (not household) money
	Split       bool   `json:"split"`       // the parts carry the categories; this row only holds the total
	Receipts    int    `json:"receipts"`    // attached receipt count
	TxnTime     string `json:"txn_time"`    // time of day in Eastern time (HH:MM:SS), from the statement
	TxnType     string `json:"txn_type"`    // the statement's own type, e.g. "General PayPal Debit Card Transaction"
	TxnStatus   string `json:"txn_status"`  // the statement's status, e.g. Completed or Pending
	Reversal    string `json:"reversal"`    // note when this payment was reversed or refunds another one
	UserEdited  bool   `json:"user_edited"` // changed by hand: a re-import keeps its date, amount, payee and category
}

// Bill is a recurring (or one-time) payment with a due date.
type Bill struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	AmountCents int64  `json:"amount_cents"`
	CategoryID  *int64 `json:"category_id"`
	AccountID   *int64 `json:"account_id"`
	StartDate   string `json:"start_date"`
	Freq        string `json:"freq"`
	Interval    int    `json:"interval"`
	Until       string `json:"until"`
	Autopay     bool   `json:"autopay"`
	RemindDays  string `json:"remind_days"`
	AssignedTo  *int64 `json:"assigned_to"`
	OwnerID     int64  `json:"owner_id"`
	Private     bool   `json:"private"`
	URL         string `json:"url"`
	Notes       string `json:"notes"`
	Active      bool   `json:"active"`
}

// BillDue is one due date of a bill.
type BillDue struct {
	BillID      int64  `json:"bill_id"`
	Name        string `json:"name"`
	Date        string `json:"date"`
	AmountCents int64  `json:"amount_cents"`
	Paid        bool   `json:"paid"`
	PaidCents   int64  `json:"paid_cents"`
	PaidDate    string `json:"paid_date"`
	Autopay     bool   `json:"autopay"`
	AssignedTo  *int64 `json:"assigned_to"`
	Overdue     bool   `json:"overdue"`
	URL         string `json:"url"`
}

func nullID(p *int64) any {
	if p == nil || *p == 0 {
		return nil
	}
	return *p
}

func idPtr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

// ---------- accounts ----------

// ListAccounts returns visible accounts with their current balance.
func (s *Store) ListAccounts(uid int64) ([]Account, error) {
	rows, err := s.DB.Query(`SELECT a.id,a.name,a.type,a.opening_cents,a.owner_id,a.private,a.archived,a.notes,a.business,a.apr_bps,a.min_payment_cents,
		a.opening_cents + COALESCE((SELECT SUM(amount_cents) FROM transactions t WHERE t.account_id=a.id),0), a.low_balance_cents
		FROM accounts a WHERE (a.private=0 OR a.owner_id=?) ORDER BY a.archived, a.name`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		var a Account
		var p, ar int
		var low sql.NullInt64
		var bz int
		if err := rows.Scan(&a.ID, &a.Name, &a.Type, &a.OpeningCents, &a.OwnerID, &p, &ar, &a.Notes, &bz, &a.APRBps, &a.MinPayment, &a.BalanceCents, &low); err != nil {
			return nil, err
		}
		a.Private, a.Archived, a.LowBalance, a.Business = p == 1, ar == 1, idPtr(low), bz == 1
		out = append(out, a)
	}
	return out, rows.Err()
}

// SaveAccount inserts (ID 0) or updates an account. Only the owner may change a private one.
func (s *Store) SaveAccount(uid int64, a *Account) error {
	a.Name = strings.TrimSpace(a.Name)
	if a.Name == "" {
		return errors.New("name is required")
	}
	if a.ID == 0 {
		res, err := s.DB.Exec(`INSERT INTO accounts(name,type,opening_cents,owner_id,private,archived,notes,low_balance_cents,business,apr_bps,min_payment_cents) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			a.Name, a.Type, a.OpeningCents, uid, b2i(a.Private), b2i(a.Archived), a.Notes, lowArg(a.LowBalance), b2i(a.Business), a.APRBps, a.MinPayment)
		if err == nil {
			a.ID, _ = res.LastInsertId()
		}
		return err
	}
	res, err := s.DB.Exec(`UPDATE accounts SET name=?,type=?,opening_cents=?,private=?,archived=?,notes=?,low_balance_cents=?,business=?,apr_bps=?,min_payment_cents=? WHERE id=? AND `+visible,
		a.Name, a.Type, a.OpeningCents, b2i(a.Private), b2i(a.Archived), a.Notes, lowArg(a.LowBalance), b2i(a.Business), a.APRBps, a.MinPayment, a.ID, uid)
	return mustChange(res, err)
}

// DeleteAccount removes an account; its transactions stay with no account.
func (s *Store) DeleteAccount(uid, id int64) error {
	return mustChange(s.DB.Exec(`DELETE FROM accounts WHERE id=? AND `+visible, id, uid))
}

func mustChange(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- categories ----------

// ListCategories returns every category.
func (s *Store) ListCategories() ([]Category, error) {
	rows, err := s.DB.Query(`SELECT id,name,kind,budget_cents,color,tax_line,rollover,rollover_from FROM categories ORDER BY kind DESC, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Category{}
	for rows.Next() {
		var c Category
		var ro int
		rows.Scan(&c.ID, &c.Name, &c.Kind, &c.BudgetCents, &c.Color, &c.TaxLine, &ro, &c.RollFrom)
		c.Rollover = ro == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

// SaveCategory inserts or updates a category.
func (s *Store) SaveCategory(c *Category) error {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		return errors.New("name is required")
	}
	if c.Kind != "income" {
		c.Kind = "expense"
	}
	if c.ID == 0 {
		res, err := s.DB.Exec(`INSERT INTO categories(name,kind,budget_cents,color,tax_line) VALUES(?,?,?,?,?)`, c.Name, c.Kind, c.BudgetCents, c.Color, c.TaxLine)
		if err != nil && strings.Contains(err.Error(), "UNIQUE") {
			return errors.New("that category exists")
		}
		if err == nil {
			c.ID, _ = res.LastInsertId()
		}
		return err
	}
	return mustChange(s.DB.Exec(`UPDATE categories SET name=?,kind=?,budget_cents=?,color=?,tax_line=? WHERE id=?`, c.Name, c.Kind, c.BudgetCents, c.Color, c.TaxLine, c.ID))
}

// DeleteCategory removes a category; transactions keep no category.
func (s *Store) DeleteCategory(id int64) error {
	return mustChange(s.DB.Exec(`DELETE FROM categories WHERE id=?`, id))
}

// ---------- transactions ----------

// TxFilter narrows ListTransactions.
// UncategorisedFilter in TxFilter.CategoryID lists the transactions that still need a category.
const UncategorisedFilter = -1

type TxFilter struct {
	From, To   string // dates, inclusive
	AccountID  int64
	CategoryID int64 // UncategorisedFilter = no category yet
	Query      string
	Limit      int
}

// ListTransactions returns visible transactions, newest first.
func (s *Store) ListTransactions(uid int64, f TxFilter) ([]Transaction, error) {
	q := `SELECT id,date,amount_cents,account_id,category_id,payee,notes,user_id,private,bill_id,external_id,source,transfer,business,split,
		(SELECT COUNT(*) FROM attachments a WHERE a.transaction_id=transactions.id),txn_time,txn_type,txn_status,reversal,user_edited FROM transactions WHERE parent_id IS NULL AND (private=0 OR user_id=?)`
	args := []any{uid}
	if f.From != "" {
		q += ` AND date>=?`
		args = append(args, f.From)
	}
	if f.To != "" {
		q += ` AND date<=?`
		args = append(args, f.To)
	}
	if f.AccountID != 0 {
		q += ` AND account_id=?`
		args = append(args, f.AccountID)
	}
	if f.CategoryID == UncategorisedFilter { // rows that still need a category; transfers and splits need none
		q += ` AND category_id IS NULL AND transfer=0 AND split=0`
	} else if f.CategoryID != 0 {
		q += ` AND category_id=?`
		args = append(args, f.CategoryID)
	}
	if f.Query != "" {
		q += ` AND (payee LIKE ? OR notes LIKE ? OR external_id LIKE ? OR reversal LIKE ?)`
		like := "%" + f.Query + "%"
		args = append(args, like, like, like, like)
	}
	if f.Limit <= 0 || f.Limit > 5000 {
		f.Limit = 1000
	}
	q += ` ORDER BY date DESC, id DESC LIMIT ?`
	args = append(args, f.Limit)
	rows, err := s.DB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Transaction{}
	for rows.Next() {
		var t Transaction
		var acc, cat, bill sql.NullInt64
		var p, tr, bz, sp, ue int
		if err := rows.Scan(&t.ID, &t.Date, &t.AmountCents, &acc, &cat, &t.Payee, &t.Notes, &t.UserID, &p, &bill, &t.ExternalID, &t.Source, &tr, &bz, &sp, &t.Receipts,
			&t.TxnTime, &t.TxnType, &t.TxnStatus, &t.Reversal, &ue); err != nil {
			return nil, err
		}
		t.AccountID, t.CategoryID, t.BillID, t.Private, t.Transfer = idPtr(acc), idPtr(cat), idPtr(bill), p == 1, tr == 1
		t.Business, t.Split, t.UserEdited = bz == 1, sp == 1, ue == 1
		out = append(out, t)
	}
	return out, rows.Err()
}

// SaveTransaction inserts or updates a transaction (private ones only by their creator).
func (s *Store) SaveTransaction(uid int64, t *Transaction) error {
	if _, err := time.Parse(DateFmt, t.Date); err != nil {
		return errors.New("date must be YYYY-MM-DD")
	}
	if t.AmountCents == 0 {
		return errors.New("amount is required")
	}
	if t.ID == 0 {
		if t.Source == "" {
			t.Source = "manual"
		}
		res, err := s.DB.Exec(`INSERT INTO transactions(date,amount_cents,account_id,category_id,payee,notes,user_id,private,bill_id,created,external_id,source,transfer,business,txn_time,txn_type,txn_status,reversal,user_edited) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			t.Date, t.AmountCents, nullID(t.AccountID), nullID(t.CategoryID), strings.TrimSpace(t.Payee), t.Notes, uid, b2i(t.Private), nullID(t.BillID), s.nowStr(), strings.TrimSpace(t.ExternalID), t.Source, b2i(t.Transfer), b2i(t.Business),
			strings.TrimSpace(t.TxnTime), strings.TrimSpace(t.TxnType), strings.TrimSpace(t.TxnStatus), strings.TrimSpace(t.Reversal), b2i(t.UserEdited))
		if err == nil {
			t.ID, _ = res.LastInsertId()
			t.UserID = uid
		}
		return err
	}
	if t.TxnTime = strings.TrimSpace(t.TxnTime); t.TxnTime != "" && !validClock(t.TxnTime) {
		return errors.New("time must be HH:MM or HH:MM:SS")
	}
	t.ExternalID = strings.TrimSpace(t.ExternalID)
	if t.ExternalID != "" && t.AccountID != nil {
		var other int64
		if s.DB.QueryRow(`SELECT id FROM transactions WHERE account_id=? AND external_id=? AND id<>?`, *t.AccountID, t.ExternalID, t.ID).Scan(&other) == nil {
			return errors.New("another transaction in this account already has that transaction ID")
		}
	}
	if err := mustChange(s.DB.Exec(`UPDATE transactions SET date=?,amount_cents=?,account_id=?,category_id=?,payee=?,notes=?,private=?,transfer=?,business=?,
		external_id=?,txn_time=?,txn_type=?,txn_status=?,reversal=?,user_edited=? WHERE id=? AND parent_id IS NULL AND (private=0 OR user_id=?)`,
		t.Date, t.AmountCents, nullID(t.AccountID), nullID(t.CategoryID), strings.TrimSpace(t.Payee), t.Notes, b2i(t.Private), b2i(t.Transfer), b2i(t.Business),
		t.ExternalID, t.TxnTime, strings.TrimSpace(t.TxnType), strings.TrimSpace(t.TxnStatus), strings.TrimSpace(t.Reversal), b2i(t.UserEdited), t.ID, uid)); err != nil {
		return err
	}
	// a changed total no longer matches its parts: drop the split
	var sum sql.NullInt64
	s.DB.QueryRow(`SELECT SUM(amount_cents) FROM transactions WHERE parent_id=?`, t.ID).Scan(&sum)
	if sum.Valid && sum.Int64 != t.AmountCents {
		s.DB.Exec(`DELETE FROM transactions WHERE parent_id=?`, t.ID)
		s.DB.Exec(`UPDATE transactions SET split=0 WHERE id=?`, t.ID)
	}
	s.DB.Exec(`UPDATE transactions SET date=?, private=?, transfer=? WHERE parent_id=?`, t.Date, b2i(t.Private), b2i(t.Transfer), t.ID)
	return nil
}

// GetTransaction returns one visible transaction.
func (s *Store) GetTransaction(uid, id int64) (*Transaction, error) {
	var t Transaction
	var acc, cat, bill sql.NullInt64
	var p, tr, bz, sp, ue int
	err := s.DB.QueryRow(`SELECT id,date,amount_cents,account_id,category_id,payee,notes,user_id,private,bill_id,external_id,source,transfer,business,split,
		txn_time,txn_type,txn_status,reversal,user_edited FROM transactions WHERE id=? AND parent_id IS NULL AND (private=0 OR user_id=?)`, id, uid).Scan(
		&t.ID, &t.Date, &t.AmountCents, &acc, &cat, &t.Payee, &t.Notes, &t.UserID, &p, &bill, &t.ExternalID, &t.Source, &tr, &bz, &sp,
		&t.TxnTime, &t.TxnType, &t.TxnStatus, &t.Reversal, &ue)
	if err != nil {
		return nil, ErrNotFound
	}
	t.AccountID, t.CategoryID, t.BillID, t.Private, t.Transfer = idPtr(acc), idPtr(cat), idPtr(bill), p == 1, tr == 1
	t.Business, t.Split, t.UserEdited = bz == 1, sp == 1, ue == 1
	return &t, nil
}

func validClock(v string) bool {
	_, e1 := time.Parse("15:04:05", v)
	_, e2 := time.Parse("15:04", v)
	return e1 == nil || e2 == nil
}

// DeleteTransaction removes a transaction (and un-pays a bill it paid).
func (s *Store) DeleteTransaction(uid, id int64) error {
	var payee, date string
	var amt, owner int64
	var priv int
	if s.DB.QueryRow(`SELECT payee,date,amount_cents,user_id,private FROM transactions WHERE id=? AND parent_id IS NULL AND (private=0 OR user_id=?)`, id, uid).Scan(&payee, &date, &amt, &owner, &priv) != nil {
		return ErrNotFound
	}
	label := fmt.Sprintf("%s %s %s", date, payee, FormatCents(amt))
	return s.trashThen("transaction", label, owner, priv == 1, uid, []partQuery{
		{"transactions", "id=? OR parent_id=?", []any{id, id}},
		{"attachments", "transaction_id=?", []any{id}},
	}, func() error {
		if err := mustChange(s.DB.Exec(`DELETE FROM transactions WHERE id=?`, id)); err != nil {
			return err
		}
		s.DB.Exec(`UPDATE bill_payments SET transaction_id=NULL WHERE transaction_id=?`, id)
		return nil
	})
}

// ---------- bills ----------

const billCols = `id,name,amount_cents,category_id,account_id,start_date,freq,interval,until,autopay,remind_days,assigned_to,owner_id,private,url,notes,active`

func scanBill(r interface{ Scan(...any) error }) (Bill, error) {
	var b Bill
	var cat, acc, asg sql.NullInt64
	var ap, p, act int
	err := r.Scan(&b.ID, &b.Name, &b.AmountCents, &cat, &acc, &b.StartDate, &b.Freq, &b.Interval, &b.Until, &ap, &b.RemindDays, &asg, &b.OwnerID, &p, &b.URL, &b.Notes, &act)
	b.CategoryID, b.AccountID, b.AssignedTo = idPtr(cat), idPtr(acc), idPtr(asg)
	b.Autopay, b.Private, b.Active = ap == 1, p == 1, act == 1
	return b, err
}

// ListBills returns visible bills (uid 0 = every bill, for the reminder engine).
func (s *Store) ListBills(uid int64) ([]Bill, error) {
	q, args := `SELECT `+billCols+` FROM bills`, []any{}
	if uid != 0 {
		q += ` WHERE ` + visible
		args = append(args, uid)
	}
	rows, err := s.DB.Query(q+` ORDER BY name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Bill{}
	for rows.Next() {
		b, err := scanBill(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// GetBill loads one visible bill.
func (s *Store) GetBill(uid, id int64) (Bill, error) {
	b, err := scanBill(s.DB.QueryRow(`SELECT `+billCols+` FROM bills WHERE id=? AND `+visible, id, uid))
	if errors.Is(err, sql.ErrNoRows) {
		return b, ErrNotFound
	}
	return b, err
}

// SaveBill inserts or updates a bill.
func (s *Store) SaveBill(uid int64, b *Bill) error {
	b.Name = strings.TrimSpace(b.Name)
	if b.Name == "" {
		return errors.New("name is required")
	}
	if _, err := time.Parse(DateFmt, b.StartDate); err != nil {
		return errors.New("first due date must be YYYY-MM-DD")
	}
	if b.Freq == "none" {
		b.Freq = "once"
	}
	if !Freqs[b.Freq] {
		return errors.New("bad repeat")
	}
	if b.Interval < 1 {
		b.Interval = 1
	}
	if b.ID == 0 {
		res, err := s.DB.Exec(`INSERT INTO bills(name,amount_cents,category_id,account_id,start_date,freq,interval,until,autopay,remind_days,assigned_to,owner_id,private,url,notes,active) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,1)`,
			b.Name, b.AmountCents, nullID(b.CategoryID), nullID(b.AccountID), b.StartDate, b.Freq, b.Interval, b.Until, b.b2iAutopay(), b.RemindDays, nullID(b.AssignedTo), uid, b2i(b.Private), b.URL, b.Notes)
		if err == nil {
			b.ID, _ = res.LastInsertId()
			b.OwnerID, b.Active = uid, true
		}
		return err
	}
	return mustChange(s.DB.Exec(`UPDATE bills SET name=?,amount_cents=?,category_id=?,account_id=?,start_date=?,freq=?,interval=?,until=?,autopay=?,remind_days=?,assigned_to=?,private=?,url=?,notes=?,active=? WHERE id=? AND `+visible,
		b.Name, b.AmountCents, nullID(b.CategoryID), nullID(b.AccountID), b.StartDate, b.Freq, b.Interval, b.Until, b.b2iAutopay(), b.RemindDays, nullID(b.AssignedTo), b2i(b.Private), b.URL, b.Notes, b2i(b.Active), b.ID, uid))
}

func (b *Bill) b2iAutopay() int { return b2i(b.Autopay) }

// DeleteBill removes a bill and its payment history (transactions stay).
func (s *Store) DeleteBill(uid, id int64) error {
	b, err := s.GetBill(uid, id)
	if err != nil {
		return err
	}
	return s.trashThen("bill", b.Name, b.OwnerID, b.Private, uid, []partQuery{
		{"bills", "id=?", []any{id}},
		{"bill_payments", "bill_id=?", []any{id}},
	}, func() error { return mustChange(s.DB.Exec(`DELETE FROM bills WHERE id=?`, id)) })
}

// BillDues expands bills into due dates within [from, to] and marks paid / overdue ones.
func (s *Store) BillDues(uid int64, from, to time.Time) ([]BillDue, error) {
	bills, err := s.ListBills(uid)
	if err != nil {
		return nil, err
	}
	paid := map[int64]map[string][2]any{}
	rows, err := s.DB.Query(`SELECT bill_id,occ_date,paid_date,amount_cents FROM bill_payments WHERE occ_date>=? AND occ_date<=?`, from.Format(DateFmt), to.Format(DateFmt))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, amt int64
		var occ, pd string
		rows.Scan(&id, &occ, &pd, &amt)
		if paid[id] == nil {
			paid[id] = map[string][2]any{}
		}
		paid[id][occ] = [2]any{pd, amt}
	}
	rows.Close()
	today := s.Now().Format(DateFmt)
	out := []BillDue{}
	for _, b := range bills {
		if !b.Active {
			continue
		}
		st, err := ParseLocal(b.StartDate)
		if err != nil {
			continue
		}
		seen := map[string]bool{}
		for _, t := range Occurrences(st, b.Freq, b.Interval, b.Until, from, to) {
			d := BillDue{BillID: b.ID, Name: b.Name, Date: t.Format(DateFmt), AmountCents: b.AmountCents, Autopay: b.Autopay, AssignedTo: b.AssignedTo, URL: b.URL}
			if p, ok := paid[b.ID][d.Date]; ok {
				d.Paid, d.PaidDate, d.PaidCents = true, p[0].(string), p[1].(int64)
			}
			d.Overdue = !d.Paid && d.Date < today
			seen[d.Date] = true
			out = append(out, d)
		}
		// payments made before the due dates were moved (RescheduleBill) keep showing as paid
		for occ, p := range paid[b.ID] {
			if !seen[occ] && occ < b.StartDate {
				out = append(out, BillDue{BillID: b.ID, Name: b.Name, Date: occ, AmountCents: b.AmountCents, Autopay: b.Autopay, AssignedTo: b.AssignedTo, URL: b.URL,
					Paid: true, PaidDate: p[0].(string), PaidCents: p[1].(int64)})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// PayBill marks one due date paid. With record=true it also adds the expense transaction.
func (s *Store) PayBill(uid, billID int64, occ, paidDate string, amount int64, record bool) error {
	return s.payBill(uid, billID, occ, paidDate, amount, record, "manual", 0)
}

// LinkBillPayment marks a due date paid by an existing (imported or emailed) transaction.
func (s *Store) LinkBillPayment(uid, billID int64, occ, paidDate string, amount, txID int64) error {
	if err := s.payBill(uid, billID, occ, paidDate, amount, false, "", txID); err != nil {
		return err
	}
	_, err := s.DB.Exec(`UPDATE transactions SET bill_id=? WHERE id=?`, billID, txID)
	return err
}

func (s *Store) payBill(uid, billID int64, occ, paidDate string, amount int64, record bool, source string, linkTx int64) error {
	b, err := s.GetBill(uid, billID)
	if err != nil {
		return err
	}
	if paidDate == "" {
		paidDate = s.Now().Format(DateFmt)
	}
	if amount == 0 {
		amount = b.AmountCents
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var txID any
	if linkTx != 0 {
		txID = linkTx
	}
	if record && amount != 0 {
		t := Transaction{Date: paidDate, AmountCents: -abs(amount), AccountID: b.AccountID, CategoryID: b.CategoryID, Payee: b.Name, Notes: "Bill due " + occ, Private: b.Private, BillID: &b.ID, Source: source}
		if err := s.SaveTransaction(uid, &t); err != nil {
			return err
		}
		txID = t.ID
	}
	_, err = s.DB.Exec(`INSERT INTO bill_payments(bill_id,occ_date,paid_date,amount_cents,user_id,transaction_id) VALUES(?,?,?,?,?,?)
		ON CONFLICT(bill_id,occ_date) DO UPDATE SET paid_date=excluded.paid_date, amount_cents=excluded.amount_cents, transaction_id=COALESCE(excluded.transaction_id, transaction_id)`, b.ID, occ, paidDate, abs(amount), uid, txID)
	return err
}

// RescheduleBill moves a bill's due dates after the paid due date occ: the next one becomes nextDue and later
// ones follow the bill's repeat from there (a monthly bill moved to the 20th stays on the 20th). Payments
// already made keep showing in the history.
func (s *Store) RescheduleBill(uid, billID int64, occ, nextDue string) error {
	if _, err := time.Parse(DateFmt, nextDue); err != nil {
		return errors.New("next due date must be YYYY-MM-DD")
	}
	if nextDue <= occ {
		return errors.New("next due date must be after the due date that was paid")
	}
	b, err := s.GetBill(uid, billID)
	if err != nil {
		return err
	}
	if b.Until != "" && b.Until < nextDue {
		b.Until = nextDue
	}
	return mustChange(s.DB.Exec(`UPDATE bills SET start_date=?, until=? WHERE id=? AND `+visible, nextDue, b.Until, billID, uid))
}

// UnpayBill clears a payment and deletes the transaction it created.
func (s *Store) UnpayBill(uid, billID int64, occ string) error {
	if _, err := s.GetBill(uid, billID); err != nil {
		return err
	}
	var tx sql.NullInt64
	s.DB.QueryRow(`SELECT transaction_id FROM bill_payments WHERE bill_id=? AND occ_date=?`, billID, occ).Scan(&tx)
	if tx.Valid {
		// remove the expense only if paying created it; an imported or emailed charge stays and is just unlinked
		s.DB.Exec(`DELETE FROM transactions WHERE id=? AND source IN ('manual','autopay') AND bill_id=?`, tx.Int64, billID)
		s.DB.Exec(`UPDATE transactions SET bill_id=NULL WHERE id=? AND bill_id=?`, tx.Int64, billID)
	}
	return mustChange(s.DB.Exec(`DELETE FROM bill_payments WHERE bill_id=? AND occ_date=?`, billID, occ))
}

func abs(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

// ---------- summary ----------

// CategorySpend is one row of the monthly budget view.
type CategorySpend struct {
	Category
	SpentCents     int64 `json:"spent_cents"`
	CarryCents     int64 `json:"carry_cents"`     // rollover from earlier months (can be negative)
	AvailableCents int64 `json:"available_cents"` // budget + carry - spent
}

// MonthSummary is the money part of the dashboard.
type MonthSummary struct {
	Month         string          `json:"month"`
	IncomeCents   int64           `json:"income_cents"`
	ExpenseCents  int64           `json:"expense_cents"`
	BudgetCents   int64           `json:"budget_cents"`
	BudgetSpent   int64           `json:"budget_spent_cents"` // spending in categories that have a budget
	BudgetLeft    int64           `json:"budget_left_cents"`  // sum of (budget - spent) over budgeted categories
	Categories    []CategorySpend `json:"categories"`
	Uncategorised int64           `json:"uncategorised_cents"`
}

// Summary totals a month ("2006-01") of visible transactions per category.
func (s *Store) Summary(uid int64, month string) (MonthSummary, error) {
	ms := MonthSummary{Month: month, Categories: []CategorySpend{}}
	start, err := time.ParseInLocation("2006-01", month, time.Local)
	if err != nil {
		return ms, errors.New("month must be YYYY-MM")
	}
	end := start.AddDate(0, 1, -1)
	cats, err := s.ListCategories()
	if err != nil {
		return ms, err
	}
	spent := map[int64]int64{}
	rows, err := s.DB.Query(`SELECT category_id, SUM(amount_cents) FROM transactions WHERE date>=? AND date<=? AND transfer=0 AND split=0 AND (private=0 OR user_id=?) GROUP BY category_id`,
		start.Format(DateFmt), end.Format(DateFmt), uid)
	if err != nil {
		return ms, err
	}
	for rows.Next() {
		var c sql.NullInt64
		var sum int64
		rows.Scan(&c, &sum)
		if c.Valid {
			spent[c.Int64] = sum
		} else {
			ms.Uncategorised = sum
		}
	}
	rows.Close()
	s.DB.QueryRow(`SELECT COALESCE(SUM(CASE WHEN amount_cents>0 THEN amount_cents END),0), COALESCE(SUM(CASE WHEN amount_cents<0 THEN -amount_cents END),0)
		FROM transactions WHERE date>=? AND date<=? AND transfer=0 AND split=0 AND (private=0 OR user_id=?)`, start.Format(DateFmt), end.Format(DateFmt), uid).Scan(&ms.IncomeCents, &ms.ExpenseCents)
	for _, c := range cats {
		cs := CategorySpend{Category: c, SpentCents: spent[c.ID]}
		if c.Kind == "expense" {
			cs.SpentCents = -cs.SpentCents // show spending as a positive number
			if c.Rollover {
				cs.CarryCents = s.carryOver(uid, c.ID, c.BudgetCents, c.RollFrom, month)
			}
			cs.AvailableCents = c.BudgetCents + cs.CarryCents - cs.SpentCents
			if c.BudgetCents > 0 {
				ms.BudgetCents += c.BudgetCents + cs.CarryCents
				ms.BudgetSpent += cs.SpentCents
			}
		}
		ms.Categories = append(ms.Categories, cs)
	}
	ms.BudgetLeft = ms.BudgetCents - ms.BudgetSpent
	return ms, nil
}

func lowArg(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}
