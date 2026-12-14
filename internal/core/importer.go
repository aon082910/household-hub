package core

import (
	"bytes"
	"crypto/sha1"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
	_ "time/tzdata" // PayPal times are turned into US Eastern time
	"unicode/utf8"
)

// Mapping tells the CSV reader which column holds what (0-based column numbers, -1 = not in this file).
type Mapping struct {
	Date        int    `json:"date"`
	Amount      int    `json:"amount"` // signed amount (negative = money out)
	Debit       int    `json:"debit"`  // money out (positive numbers), when the bank splits columns
	Credit      int    `json:"credit"` // money in
	Payee       int    `json:"payee"`
	Description int    `json:"description"`
	ID          int    `json:"id"`     // transaction id / reference
	Status      int    `json:"status"` // PayPal: only "Completed" rows are imported
	Type        int    `json:"type"`   // PayPal: transfers and holds are recognised from this
	Fee         int    `json:"fee"`
	Net         int    `json:"net"`            // sales platforms: what was paid out
	Balance     int    `json:"balance"`        // PayPal: running balance after the row
	Impact      int    `json:"balance_impact"` // PayPal business: Credit, Debit or Memo
	Time        int    `json:"time"`           // PayPal: time of day
	TimeZone    int    `json:"time_zone"`      // PayPal: PST, PDT, EST, EDT
	RefID       int    `json:"reference_id"`   // PayPal business: the transaction this one refers to
	Invert      bool   `json:"invert"`         // file shows spending as positive numbers
	DateFormat  string `json:"date_format"`
	Profile     string `json:"profile"` // "paypal" or "generic"
}

// ImportRow is one parsed line, before it is saved.
type ImportRow struct {
	Line        int    `json:"line"`
	Date        string `json:"date"`
	AmountCents int64  `json:"amount_cents"`
	Payee       string `json:"payee"`
	Notes       string `json:"notes"`
	ExternalID  string `json:"external_id"`
	Transfer    bool   `json:"transfer"`
	Business    bool   `json:"business,omitempty"`
	Category    string `json:"category,omitempty"`   // category name to set (sales platform imports)
	Skip        string `json:"skip,omitempty"`       // why the row is left out
	Status      string `json:"status,omitempty"`     // new, duplicate, update, match (filled by preview)
	TxnTime     string `json:"txn_time,omitempty"`   // HH:MM:SS, US Eastern
	TxnType     string `json:"txn_type,omitempty"`   // the file's own type, e.g. "Express Checkout Payment"
	TxnStatus   string `json:"txn_status,omitempty"` // the file's own status, e.g. "Completed"
	Reversal    string `json:"reversal,omitempty"`   // note when this row was refunded or is a refund
	Guess       string `json:"guess,omitempty"`      // category guessed from the payee, used when no rule or past entry decides
	RefID       string `json:"ref_id,omitempty"`     // id of the payment this refund or reversal undoes
	NeedRef     bool   `json:"-"`                    // a refund whose payment is not in this file: look in the account
	Stale       bool   `json:"-"`                    // moves no money: an older import of this id is removed
	Release     bool   `json:"-"`                    // a hold release whose hold is not in this file
	Deposit     bool   `json:"deposit,omitempty"`    // a PayPal direct deposit with no sender: named from past ones
}

// Parsed is a whole statement file.
type Parsed struct {
	Format  string      `json:"format"` // csv, ofx
	Headers []string    `json:"headers"`
	Mapping Mapping     `json:"mapping"`
	Rows    []ImportRow `json:"rows"`
}

var dateFormats = []string{"2006-01-02", "01/02/2006", "1/2/2006", "01/02/06", "1/2/06", "2006/01/02", "01-02-2006", "Jan 2, 2006", "January 2, 2006", "02 Jan 2006", "2 Jan 2006", "Jan 02, 2006", "20060102"}

func parseDate(s, layout string) (string, error) {
	s = strings.TrimSpace(s)
	if len(s) > 10 && (s[4] == '-' || s[4] == '/') { // 2026-11-25T10:00 or with time
		s = s[:10]
	}
	if layout != "" {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format(DateFmt), nil
		}
	}
	for _, f := range dateFormats {
		if t, err := time.Parse(f, s); err == nil {
			return t.Format(DateFmt), nil
		}
	}
	return "", fmt.Errorf("unknown date %q", s)
}

// ParseStatement reads a CSV, OFX or QFX file. m (optional) overrides the column guess.
func ParseStatement(data []byte, m *Mapping) (*Parsed, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) { // Windows-1252 exports: keep ASCII, drop the rest
		data = bytes.Map(func(r rune) rune {
			if r == utf8.RuneError {
				return -1
			}
			return r
		}, data)
	}
	head := strings.ToUpper(string(data[:min(len(data), 2000)]))
	if strings.Contains(head, "<OFX") || strings.Contains(head, "OFXHEADER") {
		return parseOFX(string(data))
	}
	return parseCSV(data, m)
}

// ---------- OFX / QFX ----------

func ofxTag(block, tag string) string {
	re := regexp.MustCompile(`(?is)<` + tag + `>([^<\r\n]*)`)
	if m := re.FindStringSubmatch(block); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func parseOFX(s string) (*Parsed, error) {
	p := &Parsed{Format: "ofx"}
	// split by <STMTTRN> manually so blocks without closing tags (OFX 1.x) still work
	parts := strings.Split(s, "<STMTTRN>")
	if len(parts) < 2 {
		parts = regexp.MustCompile(`(?i)<stmttrn>`).Split(s, -1)
	}
	for i, blk := range parts[1:] {
		if j := strings.Index(strings.ToUpper(blk), "</STMTTRN>"); j >= 0 {
			blk = blk[:j]
		}
		r := ImportRow{Line: i + 1}
		d := ofxTag(blk, "DTPOSTED")
		if len(d) >= 8 {
			if t, err := time.Parse("20060102", d[:8]); err == nil {
				r.Date = t.Format(DateFmt)
			}
		}
		amt, err := ParseCents(ofxTag(blk, "TRNAMT"))
		if err != nil || r.Date == "" {
			r.Skip = "unreadable date or amount"
		}
		r.AmountCents = amt
		r.ExternalID = ofxTag(blk, "FITID")
		r.Payee = ofxTag(blk, "NAME")
		r.Notes = ofxTag(blk, "MEMO")
		if r.Payee == "" {
			r.Payee = r.Notes
		}
		if t := strings.ToUpper(ofxTag(blk, "TRNTYPE")); t == "XFER" {
			r.Transfer = true
		}
		p.Rows = append(p.Rows, r)
	}
	if len(p.Rows) == 0 {
		return nil, errors.New("no transactions found in the OFX/QFX file")
	}
	return p, nil
}

// ---------- CSV ----------

func findCol(h []string, names ...string) int {
	for _, n := range names { // exact first
		for i, c := range h {
			if c == n {
				return i
			}
		}
	}
	for _, n := range names {
		for i, c := range h {
			if strings.Contains(c, n) {
				return i
			}
		}
	}
	return -1
}

// exactCol finds a column by its exact (lower-case) name.
func exactCol(h []string, names ...string) int {
	for _, n := range names {
		for i, c := range h {
			if c == n {
				return i
			}
		}
	}
	return -1
}

// GuessMapping picks columns from the header names. PayPal's download is recognised by its columns.
func GuessMapping(headers []string) Mapping {
	h := make([]string, len(headers))
	for i, x := range headers {
		h[i] = strings.ToLower(strings.Trim(strings.TrimLeft(x, "\ufeffï»¿"), " \""))
	}
	m := Mapping{Date: -1, Amount: -1, Debit: -1, Credit: -1, Payee: -1, Description: -1, ID: -1, Status: -1, Type: -1, Fee: -1, Net: -1,
		Balance: -1, Impact: -1, Time: -1, TimeZone: -1, RefID: -1, Profile: "generic"}
	if exactCol(h, "transaction id") >= 0 && (exactCol(h, "gross") >= 0 || exactCol(h, "net") >= 0 || exactCol(h, "total") >= 0) {
		// PayPal: personal downloads have Amount/Fees/Total, business ones Gross/Fee/Net
		m.Profile = "paypal"
		m.Date = exactCol(h, "date")
		m.Amount = exactCol(h, "net")
		if m.Amount < 0 {
			m.Amount = exactCol(h, "total")
		}
		if m.Amount < 0 {
			m.Amount = exactCol(h, "gross")
		}
		m.Payee = exactCol(h, "name")
		m.Description = findCol(h, "item title", "subject", "note")
		m.ID = exactCol(h, "transaction id")
		m.Status = exactCol(h, "status")
		m.Type = exactCol(h, "type")
		m.Balance = exactCol(h, "balance")
		m.Impact = exactCol(h, "balance impact")
		m.Time = exactCol(h, "time")
		m.TimeZone = exactCol(h, "timezone", "time zone")
		m.RefID = exactCol(h, "reference txn id")
		return m
	}
	// sales platforms (Etsy, Stripe, Shopify, Gumroad...): a fee column next to the sale amount
	if fee := findCol(h, "fee"); fee >= 0 {
		if amt := findCol(h, "gross", "amount", "sale price", "price", "charges", "total"); amt >= 0 && amt != fee {
			m.Profile = "platform"
			m.Date = findCol(h, "created", "date")
			m.Amount, m.Fee, m.Net = amt, fee, findCol(h, "net")
			m.Payee = findCol(h, "title", "item name", "product", "item", "description", "info", "name")
			m.Description = findCol(h, "info", "order", "description", "source")
			if m.Description == m.Payee {
				m.Description = -1
			}
			m.ID = findCol(h, "transaction id", "order id", "charge id", "id", "order number", "order")
			m.Type = findCol(h, "type")
			m.Status = findCol(h, "status")
			return m
		}
	}
	m.Date = findCol(h, "posted date", "transaction date", "date")
	m.Amount = findCol(h, "amount", "transaction amount")
	if m.Amount < 0 {
		m.Debit = findCol(h, "debit", "withdrawal", "money out", "outflow")
		m.Credit = findCol(h, "credit", "deposit", "money in", "inflow")
	}
	m.Payee = findCol(h, "payee", "counterparty", "merchant", "name", "description")
	m.Description = findCol(h, "memo", "reference", "description", "details")
	if m.Description == m.Payee {
		m.Description = -1
	}
	m.ID = findCol(h, "transaction id", "reference number", "reference id", "fitid", "id")
	m.Status = findCol(h, "status")
	m.Type = findCol(h, "type", "category")
	return m
}

func cell(rec []string, i int) string {
	if i < 0 || i >= len(rec) {
		return ""
	}
	return strings.TrimSpace(rec[i])
}

var paypalTransferTypes = regexp.MustCompile(`(?i)transfer|bank deposit|withdraw|card deposit|add funds|funding|general credit card deposit|currency conversion`)

func parseCSV(data []byte, m *Mapping) (*Parsed, error) {
	first := string(data[:min(len(data), 4000)])
	delim := ','
	if strings.Count(first, ";") > strings.Count(first, ",") {
		delim = ';'
	} else if strings.Count(first, "\t") > strings.Count(first, ",") {
		delim = '\t'
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.Comma = delim
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	recs, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("not a readable CSV file: %w", err)
	}
	// the header is the first row that looks like column names (some banks put account info above it)
	hi := -1
	for i, rec := range recs {
		if i > 15 {
			break
		}
		j := strings.ToLower(strings.Join(rec, "|"))
		if (strings.Contains(j, "date") || strings.Contains(j, "created")) && (strings.Contains(j, "amount") || strings.Contains(j, "debit") || strings.Contains(j, "gross") || strings.Contains(j, "withdraw") || strings.Contains(j, "price") || strings.Contains(j, "charges")) {
			hi = i
			break
		}
	}
	if hi < 0 {
		return nil, errors.New("could not find a header row with a date and an amount column")
	}
	p := &Parsed{Format: "csv", Headers: recs[hi]}
	if g := GuessMapping(recs[hi]); m == nil || m.Date < 0 || g.Profile == "paypal" {
		m = &g // PayPal's columns are always the same, so a mapping saved earlier never overrides them
	}
	p.Mapping = *m
	seen := map[string]int{}
	var prevBal *int64
	for n, rec := range recs[hi+1:] {
		var pendingFee *ImportRow
		if len(rec) == 0 || strings.TrimSpace(strings.Join(rec, "")) == "" {
			continue
		}
		row := ImportRow{Line: hi + n + 2, Payee: cell(rec, m.Payee), Notes: cell(rec, m.Description), ExternalID: cell(rec, m.ID)}
		d, err := parseDate(cell(rec, m.Date), m.DateFormat)
		if err != nil {
			row.Skip = err.Error()
		}
		row.Date = d
		var amt int64
		if m.Profile == "platform" {
			amt, err = platformCents(cell(rec, m.Amount))
		} else if m.Amount >= 0 {
			amt, err = ParseCents(cell(rec, m.Amount))
		} else {
			var dr, cr int64
			dr, err = ParseCents(cell(rec, m.Debit))
			if err == nil {
				cr, err = ParseCents(cell(rec, m.Credit))
			}
			amt = cr - abs(dr)
		}
		if err != nil && row.Skip == "" {
			row.Skip = "unreadable amount"
		}
		if m.Invert {
			amt = -amt
		}
		row.AmountCents = amt
		typ := cell(rec, m.Type)
		if m.Profile == "paypal" {
			paypalRow(&row, rec, m, typ, &prevBal)
		} else if m.Profile == "platform" {
			fee, _ := platformCents(cell(rec, m.Fee))
			net, _ := platformCents(cell(rec, m.Net))
			st := strings.ToLower(cell(rec, m.Status))
			switch {
			case st != "" && (strings.Contains(st, "pending") || strings.Contains(st, "fail") || strings.Contains(st, "void")):
				row.Skip = "status " + st
			case platformPayout.MatchString(typ):
				row.Transfer = true // money moved to the bank: the bank import shows the other side
				if row.AmountCents == 0 {
					row.AmountCents = net
				}
				if row.AmountCents > 0 {
					row.AmountCents = -row.AmountCents
				}
			default:
				row.Business = true
				if row.AmountCents == 0 && net != 0 {
					row.AmountCents = net
					fee = 0
				}
				row.Category = platformCategory(typ+" "+row.Payee, row.AmountCents)
				if fee != 0 && row.Skip == "" {
					pendingFee = &ImportRow{Line: row.Line, Date: row.Date, AmountCents: -abs(fee), Payee: "Fees: " + row.Payee, Business: true, Category: "Business: Bank & payment fees"}
				}
			}
			if row.Payee == "" {
				row.Payee = typ
			}
		} else if regexp.MustCompile(`(?i)transfer`).MatchString(typ) {
			row.Transfer = true
		}
		if row.Notes == row.Payee {
			row.Notes = ""
		}
		if row.AmountCents == 0 && row.Skip == "" {
			row.Skip = "zero amount"
		}
		if row.ExternalID == "" && row.Skip == "" {
			// no id in the file: a stable fingerprint, so importing the same file twice adds nothing
			k := row.Date + "|" + fmt.Sprint(row.AmountCents) + "|" + strings.ToLower(row.Payee) + "|" + strings.ToLower(row.Notes)
			seen[k]++
			h := sha1.Sum([]byte(k + "|" + fmt.Sprint(seen[k])))
			row.ExternalID = "h:" + hex.EncodeToString(h[:8])
		}
		p.Rows = append(p.Rows, row)
		if pendingFee != nil {
			pendingFee.ExternalID = row.ExternalID + ":fee"
			p.Rows = append(p.Rows, *pendingFee)
		}
	}
	if m.Profile == "paypal" {
		paypalPairs(p.Rows)
	}
	return p, nil
}

// ---------- saving ----------

// SaveMapping remembers the column mapping for an account.
func (s *Store) SaveMapping(accountID int64, m Mapping) {
	b, _ := json.Marshal(m)
	s.DB.Exec(`INSERT INTO import_profiles(account_id,mapping) VALUES(?,?) ON CONFLICT(account_id) DO UPDATE SET mapping=excluded.mapping`, accountID, string(b))
}

// LoadMapping returns the saved mapping for an account, or nil.
func (s *Store) LoadMapping(accountID int64) *Mapping {
	var js string
	if s.DB.QueryRow(`SELECT mapping FROM import_profiles WHERE account_id=?`, accountID).Scan(&js) != nil {
		return nil
	}
	var m Mapping
	if json.Unmarshal([]byte(js), &m) != nil {
		return nil
	}
	return &m
}

// findDuplicate looks for the same money movement already recorded: same external id, or (from another
// source) same account, same amount, date within 3 days and no id of its own yet.
func (s *Store) findDuplicate(accountID int64, t *Transaction) (id int64, exact bool) {
	if t.ExternalID != "" {
		if s.DB.QueryRow(`SELECT id FROM transactions WHERE account_id=? AND external_id=?`, accountID, t.ExternalID).Scan(&id) == nil {
			return id, true
		}
	}
	d, err := time.Parse(DateFmt, t.Date)
	if err != nil {
		return 0, false
	}
	err = s.DB.QueryRow(`SELECT id FROM transactions WHERE account_id=? AND amount_cents=? AND date>=? AND date<=? AND source<>? AND (external_id='' OR source IN ('manual','autopay') OR ?='email')
		ORDER BY abs(julianday(date)-julianday(?)) LIMIT 1`,
		accountID, t.AmountCents, d.AddDate(0, 0, -3).Format(DateFmt), d.AddDate(0, 0, 3).Format(DateFmt), t.Source, t.Source, t.Date).Scan(&id)
	if err != nil {
		return 0, false
	}
	return id, false
}

// AddImported saves one imported or emailed transaction unless it is already there. It returns "added",
// "duplicate" (same id already saved) or "matched" (an existing entry from another source was the same payment;
// it gets this id so later imports also see it).
func (s *Store) AddImported(uid int64, t *Transaction) (string, error) {
	return s.addImported(uid, t, nil)
}

// addImported is AddImported with a category guess, used only when no rule and no earlier entry decides.
func (s *Store) addImported(uid int64, t *Transaction, guess *int64) (string, error) {
	if t.AccountID == nil {
		return "", errors.New("pick an account")
	}
	s.mu.Lock()
	id, exact := s.findDuplicate(*t.AccountID, t)
	if id != 0 {
		if !exact && t.ExternalID != "" {
			s.DB.Exec(`UPDATE transactions SET external_id=? WHERE id=? AND external_id=''`, t.ExternalID, id)
		}
		s.mu.Unlock()
		t.ID = id
		if exact {
			return "duplicate", nil
		}
		return "matched", nil
	}
	var accBiz int
	s.DB.QueryRow(`SELECT business FROM accounts WHERE id=?`, *t.AccountID).Scan(&accBiz)
	if accBiz == 1 {
		t.Business = true // e.g. the business bank account
	}
	s.applyRules(t)
	if t.CategoryID == nil && t.Payee != "" && !t.Transfer { // learn the category from the last entry with this payee
		t.CategoryID = s.learnedCategory(t.Payee)
	}
	if t.CategoryID == nil {
		t.CategoryID = guess
	}
	err := s.SaveTransaction(uid, t)
	s.mu.Unlock()
	if err != nil {
		return "", err
	}
	if t.AmountCents < 0 && !t.Transfer {
		s.MatchBill(uid, t)
	}
	return "added", nil
}

// learnedCategory is the category a person gave the last entry with this payee (imported rows they did not
// touch do not count: their category was only a guess).
func (s *Store) learnedCategory(payee string) *int64 {
	var c sql.NullInt64
	s.DB.QueryRow(`SELECT category_id FROM transactions WHERE lower(payee)=lower(?) AND category_id IS NOT NULL AND (user_edited=1 OR source<>'import')
		ORDER BY date DESC LIMIT 1`, payee).Scan(&c)
	return idPtr(c)
}

func words(s string) []string {
	var out []string
	for _, w := range regexp.MustCompile(`[a-z0-9]+`).FindAllString(strings.ToLower(s), -1) {
		if len(w) >= 3 {
			out = append(out, w)
		}
	}
	return out
}

// strongWord: one long, specific word of the bill's name is in the payee ("Storage bill" in "PY *STORAGE UNIT RENTA").
// Only used together with the same amount.
func strongWord(billName, payee string) bool {
	p := strings.ToLower(payee)
	for _, w := range words(billName) {
		if len(w) >= 5 && !genericBillWords[w] && strings.Contains(p, w) {
			return true
		}
	}
	return false
}

var genericBillWords = map[string]bool{"bills": true, "payment": true, "monthly": true, "yearly": true, "lease": true, "service": true, "account": true}

// billMatches: the bill's name words all appear in the payee or notes ("Straight Talk" in "STRAIGHTTALK*AIRTIME").
func billMatches(billName, text string) bool {
	t := strings.ToLower(text)
	squashed := strings.NewReplacer(" ", "", "*", "", "-", "", ".", "").Replace(t)
	ws := words(billName)
	if len(ws) == 0 {
		return false
	}
	all := true
	for _, w := range ws {
		if !strings.Contains(t, w) {
			all = false
		}
	}
	return all || strings.Contains(squashed, strings.Join(ws, ""))
}

// MatchBill marks the closest unpaid due date (within 7 days) of a bill whose name matches this charge as paid
// by it. It returns the bill id or 0.
func (s *Store) MatchBill(uid int64, t *Transaction) int64 {
	d, err := ParseLocal(t.Date)
	if err != nil {
		return 0
	}
	bills, _ := s.ListBills(uid)
	type cand struct {
		b    Bill
		occ  string
		dist float64
	}
	var cs []cand
	for _, b := range bills {
		if !b.Active || !(billMatches(b.Name, t.Payee) || billMatches(b.Name, t.Notes)) {
			continue
		}
		if t.BillID != nil && *t.BillID != b.ID {
			continue
		}
		dues, _ := s.BillDues(uid, d.AddDate(0, 0, -7), d.AddDate(0, 0, 7))
		for _, du := range dues {
			if du.BillID != b.ID || du.Paid {
				continue
			}
			dd, _ := ParseLocal(du.Date)
			cs = append(cs, cand{b, du.Date, abs64f(dd.Sub(d).Hours())})
		}
	}
	if len(cs) == 0 {
		return 0
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].dist < cs[j].dist })
	c := cs[0]
	if err := s.LinkBillPayment(uid, c.b.ID, c.occ, t.Date, abs(t.AmountCents), t.ID); err != nil {
		return 0
	}
	if c.b.AmountCents != abs(t.AmountCents) && c.b.Freq != "once" { // the bill's amount changed: use the new one from now on
		s.DB.Exec(`UPDATE bills SET amount_cents=? WHERE id=?`, abs(t.AmountCents), c.b.ID)
	}
	return c.b.ID
}

func abs64f(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

// PreviewImport marks each row new / duplicate / match without saving anything. A PayPal row whose id is already
// saved is "update": the import brings that entry up to date instead of skipping it.
func (s *Store) PreviewImport(accountID int64, p *Parsed) map[string]int {
	counts := map[string]int{}
	paypal := p.Format == "csv" && p.Mapping.Profile == "paypal"
	for i := range p.Rows {
		r := &p.Rows[i]
		if r.Skip != "" {
			r.Status = "skip"
			counts["skip"]++
			continue
		}
		t := Transaction{Date: r.Date, AmountCents: r.AmountCents, ExternalID: r.ExternalID, Source: "import"}
		if r.Deposit { // show the name a past deposit gives it
			t.TxnType = r.TxnType
			if s.learnDeposit(accountID, &t); t.Payee != "" {
				r.Payee = t.Payee
			}
		}
		id, exact := s.findDuplicate(accountID, &t)
		switch {
		case id != 0 && exact && paypal:
			r.Status = "update"
		case id != 0 && exact:
			r.Status = "duplicate"
		case id != 0:
			r.Status = "match"
		default:
			r.Status = "new"
		}
		counts[r.Status]++
	}
	return counts
}

// CommitImport saves the rows of a parsed file into an account. A row whose id is already saved is brought up
// to date (time, type, status, and the rest unless someone edited it). For PayPal, older imports of rows that
// moved no money are removed, and refunds are linked to their payments.
func (s *Store) CommitImport(uid, accountID int64, p *Parsed, private bool) (map[string]int, error) {
	counts := map[string]int{}
	paypal := p.Format == "csv" && p.Mapping.Profile == "paypal"
	for _, r := range p.Rows {
		if paypal && r.ExternalID != "" {
			// a fee line split off by an older import
			counts["removed"] += s.removeImported(uid, accountID, r.ExternalID+":fee")
		}
		if r.Skip != "" {
			if paypal && r.Stale && r.ExternalID != "" {
				counts["removed"] += s.removeImported(uid, accountID, r.ExternalID)
			}
			counts["skip"]++
			continue
		}
		if r.Release { // a hold from an earlier file was released: drop that hold
			if s.removeHold(uid, accountID, r) {
				counts["hold released"]++
			}
			counts["removed"] += s.removeImported(uid, accountID, r.ExternalID)
			counts["skip"]++
			continue
		}
		acc := accountID
		t := Transaction{Date: r.Date, AmountCents: r.AmountCents, AccountID: &acc, Payee: r.Payee, Notes: r.Notes, ExternalID: r.ExternalID, Source: "import",
			Transfer: r.Transfer, Private: private, Business: r.Business, TxnTime: r.TxnTime, TxnType: r.TxnType, TxnStatus: r.TxnStatus, Reversal: r.Reversal}
		if r.Category != "" {
			t.CategoryID = s.categoryByName(r.Category)
		}
		var guess *int64
		if r.Guess != "" {
			guess = s.categoryByName(r.Guess)
		}
		if r.Deposit {
			s.learnDeposit(accountID, &t)
		}
		if paypal {
			if done, err := s.updateImported(accountID, &t, guess); err != nil {
				return counts, fmt.Errorf("line %d: %w", r.Line, err)
			} else if done {
				counts["updated"]++
				s.linkRefund(accountID, r)
				continue
			}
		}
		st, err := s.addImported(uid, &t, guess)
		if err != nil {
			return counts, fmt.Errorf("line %d: %w", r.Line, err)
		}
		if st != "added" && paypal { // matched an entry made by hand: give it the file's details too
			s.DB.Exec(`UPDATE transactions SET txn_time=?,txn_type=?,txn_status=?,reversal=CASE WHEN reversal='' THEN ? ELSE reversal END WHERE id=?`,
				t.TxnTime, t.TxnType, t.TxnStatus, t.Reversal, t.ID)
		}
		if paypal {
			s.linkRefund(accountID, r)
		}
		counts[st]++
	}
	if paypal {
		counts["merged"] = s.mergeManualBills(uid, accountID)
		counts["wallet pairs"] = s.pairPayPalWallet(accountID)
	}
	if p.Format == "csv" {
		s.SaveMapping(accountID, p.Mapping)
	}
	return counts, nil
}

// learnDeposit names a direct deposit after an earlier named one in this account (named by the person, or
// learned from one they named, so a benefit keeps its name after a yearly raise): the same amount
// within a year (a benefit), else the nearest amount within 45 days that is no more than 40% off (a paycheck).
func (s *Store) learnDeposit(accountID int64, t *Transaction) {
	rows, err := s.DB.Query(`SELECT payee,category_id,amount_cents,abs(julianday(date)-julianday(?)) FROM transactions
		WHERE account_id=? AND transfer=0 AND amount_cents>0 AND txn_type=? AND external_id<>? AND parent_id IS NULL
		AND payee<>'' AND payee<>? AND abs(julianday(date)-julianday(?))<=366`, t.Date, accountID, t.TxnType, t.ExternalID, DirectDepositPayee, t.Date)
	if err != nil {
		return
	}
	defer rows.Close()
	best, bestScore := -1.0, 0.0
	var payee string
	var cat sql.NullInt64
	for rows.Next() {
		var p string
		var c sql.NullInt64
		var amt int64
		var days float64
		if rows.Scan(&p, &c, &amt, &days) != nil {
			continue
		}
		ratio := float64(t.AmountCents) / float64(amt)
		var score float64
		switch {
		case amt == t.AmountCents:
			score = days / 1000 // exact amount wins, the nearest date first
		case days <= 45 && ratio >= 0.6 && ratio <= 1/0.6:
			score = 1 + math.Abs(math.Log(ratio)) + days/1000
		default:
			continue
		}
		if best < 0 || score < bestScore {
			best, bestScore, payee, cat = 1, score, p, c
		}
	}
	if best < 0 {
		return
	}
	t.Payee = payee
	if cat.Valid {
		c := cat.Int64
		t.CategoryID = &c
	}
}

// mergeManualBills: a bill marked paid by hand made its own entry. When the import brings the real charge (same
// amount, a matching name, within 20 days), the real charge takes over the bill and the hand-made entry goes.
// pairPayPalWallet marks PayPal's own pairs as a wallet transfer between the household's accounts: two lines named
// PayPal on the same day for the same amount, one in and one out (a crypto buy and sell, or money moved to and from
// PayPal Savings). Lines the person edited keep their own category. It returns how many lines it changed.
func (s *Store) pairPayPalWallet(accountID int64) int {
	cat := s.categoryByName(WalletTransferCategory)
	if cat == nil {
		return 0
	}
	type line struct {
		id     int64
		fix    bool
		edited bool
	}
	rows, err := s.DB.Query(`SELECT id,date,amount_cents,(transfer=0 OR category_id IS NULL OR category_id<>?),user_edited FROM transactions
		WHERE account_id=? AND split=0 AND parent_id IS NULL AND amount_cents<>0 AND lower(payee) LIKE '%paypal%' ORDER BY id`, *cat, accountID)
	if err != nil {
		return 0
	}
	type key struct {
		date   string
		amount int64
	}
	in, out := map[key][]line{}, map[key][]line{}
	for rows.Next() {
		var l line
		var date string
		var amount int64
		rows.Scan(&l.id, &date, &amount, &l.fix, &l.edited)
		if amount > 0 {
			in[key{date, amount}] = append(in[key{date, amount}], l)
		} else {
			out[key{date, -amount}] = append(out[key{date, -amount}], l)
		}
	}
	rows.Close()
	n := 0
	for k, ins := range in {
		outs := out[k]
		for i := 0; i < len(ins) && i < len(outs); i++ {
			for _, l := range []line{ins[i], outs[i]} {
				if l.fix && !l.edited {
					if _, err := s.DB.Exec(`UPDATE transactions SET category_id=?,transfer=1,business=0 WHERE id=?`, *cat, l.id); err == nil {
						n++
					}
				}
			}
		}
	}
	return n
}

func (s *Store) mergeManualBills(uid, accountID int64) int {
	type manual struct {
		id, bill   int64
		date, name string
		amount     int64
		cat        sql.NullInt64
		notes      string
	}
	rows, err := s.DB.Query(`SELECT t.id,t.bill_id,t.date,t.amount_cents,t.payee,b.name,t.category_id,t.notes FROM transactions t JOIN bills b ON b.id=t.bill_id
		WHERE t.account_id=? AND t.source<>'import' AND t.external_id='' AND t.parent_id IS NULL`, accountID)
	if err != nil {
		return 0
	}
	var ms []manual
	var names []string
	for rows.Next() {
		var m manual
		var payee string
		rows.Scan(&m.id, &m.bill, &m.date, &m.amount, &payee, &m.name, &m.cat, &m.notes)
		ms = append(ms, m)
		names = append(names, payee)
	}
	rows.Close()
	n := 0
	for i, m := range ms {
		cs, err := s.DB.Query(`SELECT id,payee FROM transactions WHERE account_id=? AND source='import' AND bill_id IS NULL AND parent_id IS NULL AND amount_cents=?
			AND abs(julianday(date)-julianday(?))<=20 ORDER BY abs(julianday(date)-julianday(?))`, accountID, m.amount, m.date, m.date)
		if err != nil {
			continue
		}
		var target int64
		for cs.Next() {
			var id int64
			var payee string
			cs.Scan(&id, &payee)
			if target == 0 && (billMatches(m.name, payee) || billMatches(names[i], payee) || strongWord(m.name, payee)) {
				target = id
			}
		}
		cs.Close()
		if target == 0 {
			continue
		}
		s.DB.Exec(`UPDATE transactions SET bill_id=?,category_id=coalesce(?,category_id),notes=CASE WHEN ?='' THEN notes WHEN notes='' THEN ? ELSE notes||' · '||? END WHERE id=?`,
			m.bill, nullID(idPtr(m.cat)), m.notes, m.notes, m.notes, target)
		s.DB.Exec(`UPDATE bill_payments SET transaction_id=? WHERE transaction_id=?`, target, m.id)
		if s.DeleteTransaction(uid, m.id) == nil {
			n++
		}
	}
	return n
}

// guessable categories: an older import may have set these wrongly, so a new import may replace them.
var guessedCategories = []string{"Business: Sales", "Business: Advertising", "Business: Bank & payment fees"}

// updateImported brings an already saved row with the same id up to date. It reports false when there is none.
func (s *Store) updateImported(accountID int64, t *Transaction, guess *int64) (bool, error) {
	var id int64
	var edited int
	var cat sql.NullInt64
	var catName sql.NullString
	if s.DB.QueryRow(`SELECT t.id,t.user_edited,t.category_id,c.name FROM transactions t LEFT JOIN categories c ON c.id=t.category_id
		WHERE t.account_id=? AND t.external_id=? AND t.parent_id IS NULL`, accountID, t.ExternalID).Scan(&id, &edited, &cat, &catName) != nil {
		return false, nil
	}
	t.ID = id
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.DB.Exec(`UPDATE transactions SET txn_time=?,txn_type=?,txn_status=?,reversal=CASE WHEN reversal='' THEN ? ELSE reversal END WHERE id=?`,
		t.TxnTime, t.TxnType, t.TxnStatus, t.Reversal, id); err != nil {
		return true, err
	}
	if edited == 1 {
		return true, nil // the person's own changes stay
	}
	if _, err := s.DB.Exec(`UPDATE transactions SET date=?,amount_cents=?,payee=?,notes=?,transfer=? WHERE id=?`,
		t.Date, t.AmountCents, t.Payee, t.Notes, b2i(t.Transfer), id); err != nil {
		return true, err
	}
	replace := !cat.Valid
	for _, n := range guessedCategories {
		if catName.String == n {
			replace = true
		}
	}
	if !replace {
		return true, nil
	}
	c := t.CategoryID
	if c == nil {
		tmp := *t
		tmp.CategoryID = nil
		if s.applyRules(&tmp) {
			c = tmp.CategoryID
		}
	}
	if c == nil && !t.Transfer {
		c = s.learnedCategory(t.Payee)
	}
	if c == nil {
		c = guess
	}
	s.DB.Exec(`UPDATE transactions SET category_id=? WHERE id=?`, nullID(c), id)
	return true, nil
}

// removeImported moves an imported row nobody edited to "recently deleted". It returns 1 if it did.
func (s *Store) removeImported(uid, accountID int64, externalID string) int {
	var id int64
	if s.DB.QueryRow(`SELECT id FROM transactions WHERE account_id=? AND external_id=? AND source='import' AND user_edited=0 AND parent_id IS NULL`,
		accountID, externalID).Scan(&id) != nil {
		return 0
	}
	if s.DeleteTransaction(uid, id) != nil {
		return 0
	}
	return 1
}

// removeHold finds the hold a release belongs to (same amount, up to 30 days before) and removes it.
func (s *Store) removeHold(uid, accountID int64, r ImportRow) bool {
	d, err := time.Parse(DateFmt, r.Date)
	if err != nil {
		return false
	}
	var id int64
	if s.DB.QueryRow(`SELECT id FROM transactions WHERE account_id=? AND amount_cents=? AND date>=? AND date<=? AND source='import' AND user_edited=0
		AND (txn_type LIKE 'Account Hold%' OR txn_type='General Hold') ORDER BY date LIMIT 1`,
		accountID, -r.AmountCents, d.AddDate(0, 0, -30).Format(DateFmt), r.Date).Scan(&id) != nil {
		return false
	}
	return s.DeleteTransaction(uid, id) == nil
}

// linkRefund writes the reversal note on the payment a refund or reversal undoes.
func (s *Store) linkRefund(accountID int64, r ImportRow) {
	if r.RefID == "" && r.NeedRef { // the payment came in an earlier file
		d, err := time.Parse(DateFmt, r.Date)
		if err != nil {
			return
		}
		var ext, date string
		if s.DB.QueryRow(`SELECT external_id,date FROM transactions WHERE account_id=? AND amount_cents=? AND date<=? AND date>=? AND external_id<>? AND external_id<>''
			AND reversal='' AND (lower(payee)=lower(?) OR (txn_type LIKE '%Deposit%' AND ? LIKE '%Deposit%')) ORDER BY date DESC LIMIT 1`,
			accountID, -r.AmountCents, r.Date, d.AddDate(0, 0, -180).Format(DateFmt), r.ExternalID, r.Payee, r.TxnType).Scan(&ext, &date) != nil {
			return
		}
		r.RefID = ext
		s.DB.Exec(`UPDATE transactions SET reversal=? WHERE account_id=? AND external_id=?`, r.TxnType+" of "+ext+" from "+date, accountID, r.ExternalID)
	}
	if r.RefID == "" {
		return
	}
	s.DB.Exec(`UPDATE transactions SET reversal=? WHERE account_id=? AND external_id=? AND reversal=''`,
		"Reversed on "+r.Date+" by "+r.ExternalID+" ("+r.TxnType+")", accountID, r.RefID)
}

var platformPayout = regexp.MustCompile(`(?i)payout|deposit|transfer|withdraw`)

// platformCents reads sales-platform amounts, where "--" or an empty cell means nothing.
func platformCents(v string) (int64, error) {
	v = strings.TrimSpace(v)
	if v == "" || v == "--" || v == "-" {
		return 0, nil
	}
	return ParseCents(strings.ReplaceAll(v, "USD", ""))
}

// platformCategory picks a business category for a sales-platform line.
func platformCategory(text string, amount int64) string {
	t := strings.ToLower(text)
	switch {
	case strings.Contains(t, "fee") || strings.Contains(t, "listing") || strings.Contains(t, "processing"):
		return "Business: Bank & payment fees"
	case strings.Contains(t, "marketing") || strings.Contains(t, "ads") || strings.Contains(t, "advert") || strings.Contains(t, "promot"):
		return "Business: Advertising"
	case strings.Contains(t, "shipping") || strings.Contains(t, "postage") || strings.Contains(t, "label"):
		return "Business: Shipping & postage"
	case amount < 0 && !strings.Contains(t, "refund"):
		return "Business: Bank & payment fees"
	}
	return "Business: Sales"
}

// categoryByName finds a category id by its name.
func (s *Store) categoryByName(name string) *int64 {
	var id int64
	if s.DB.QueryRow(`SELECT id FROM categories WHERE name=?`, name).Scan(&id) != nil {
		return nil
	}
	return &id
}
