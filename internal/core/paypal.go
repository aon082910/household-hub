package core

import (
	"regexp"
	"strings"
	"time"
)

// PayPal's activity download lists every stage of a payment: authorizations, holds, hold releases, pending
// and final rows, refunds and reversals. Only some of them move money. The Balance column tells which: a row
// moves money when the balance changed by exactly its amount since the row before it. Business downloads also
// say it in "Balance Impact" (Memo = no money moved).

// WalletTransferCategory is the category for money moved between the household's own PayPal accounts.
const WalletTransferCategory = "Wallet Transfer"

// ownPayPal are names of the household's own PayPal accounts: money to or from them is a wallet transfer.
var ownPayPal = regexp.MustCompile(`(?i)endless\s*xpressions|mts\s*3d\s*printing|allornothinghq|^joseph pritt$|^paypal cash$`)

var paypalHold = regexp.MustCompile(`(?i)^(account hold|general hold$)`)
var paypalRelease = regexp.MustCompile(`(?i)^(reversal of general account hold|general hold release)$`)
var paypalRefund = regexp.MustCompile(`(?i)refund|reversal|chargeback`)
var paypalAuth = regexp.MustCompile(`(?i)authorization|pending|request|invoice|order`)

// paypalDepositType: money paid into the PayPal balance from outside, such as a paycheck or a benefit. PayPal's
// download names no sender for it ("PayPal Inc."), so it is income, not a transfer from the household's bank.
var paypalDepositType = regexp.MustCompile(`(?i)^electronic funds transfer funding$|direct deposit`)

// DirectDepositPayee names a direct deposit until a past one tells who sent it.
const DirectDepositPayee = "Direct deposit"

// paypalRow fills the PayPal parts of one row: Eastern time, type, status, whether it moved money and a
// category guess. prevBal carries the running balance from row to row.
func paypalRow(row *ImportRow, rec []string, m *Mapping, typ string, prevBal **int64) {
	st := cell(rec, m.Status)
	row.TxnType, row.TxnStatus = typ, st
	if row.Date != "" {
		row.Date, row.TxnTime = easternTime(row.Date, cell(rec, m.Time), cell(rec, m.TimeZone))
	}
	moves := true
	if m.Impact >= 0 {
		moves = !strings.EqualFold(cell(rec, m.Impact), "memo")
	} else if m.Balance >= 0 {
		if bal, err := ParseCents(cell(rec, m.Balance)); err == nil && cell(rec, m.Balance) != "" {
			if *prevBal != nil {
				moves = bal-**prevBal == row.AmountCents
			} else { // first row of the file: nothing to compare with
				moves = bal == row.AmountCents || (strings.EqualFold(st, "completed") && !paypalAuth.MatchString(typ))
			}
			*prevBal = &bal
		}
	} else { // no balance column: trust the status
		moves = (st == "" || strings.EqualFold(st, "completed")) && !paypalAuth.MatchString(typ)
	}
	if row.AmountCents == 0 {
		moves = false
	}
	if !moves && row.Skip == "" {
		row.Skip = "no money moved (" + strings.TrimSpace(typ+" "+st) + ")"
		row.Stale = true
	}
	if row.RefID == "" && m.RefID >= 0 {
		row.RefID = cell(rec, m.RefID)
	}
	name := strings.TrimSpace(row.Payee)
	switch {
	case name == "" && strings.Contains(strings.ToLower(typ), "open wallet"):
		row.Payee = "PayPal Savings"
		if row.AmountCents > 0 {
			row.Notes = joinNote(row.Notes, "PayPal Savings to PayPal balance")
		} else {
			row.Notes = joinNote(row.Notes, "PayPal balance to PayPal Savings")
		}
		row.Transfer, row.Category = true, WalletTransferCategory
	case name != "" && ownPayPal.MatchString(name):
		row.Transfer, row.Category = true, WalletTransferCategory
		row.Notes = joinNote(row.Notes, "Between own PayPal accounts")
	case paypalHold.MatchString(typ) || paypalRelease.MatchString(typ):
		// holds are sorted out by paypalPairs
	case paypalDepositType.MatchString(typ) && row.AmountCents >= 100 && (name == "" || strings.EqualFold(name, "paypal inc.")):
		// a bank's tiny test deposits stay transfers
		row.Payee, row.Deposit = DirectDepositPayee, true
		row.Notes = joinNote(row.Notes, "Direct deposit (PayPal names no sender)")
	case paypalTransferTypes.MatchString(typ):
		row.Transfer = true // bank or card: the other account's import shows the other side
	default:
		row.Guess = guessCategory(name + " " + row.Notes)
	}
	if row.Payee == "" {
		row.Payee = typ
	}
}

func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	return a + " · " + b
}

// easternTime turns a PayPal date and time in its stated zone into the US Eastern date and time.
func easternTime(date, clock, zone string) (string, string) {
	if clock == "" {
		return date, ""
	}
	off, ok := map[string]int{"PST": -8, "PDT": -7, "MST": -7, "MDT": -6, "CST": -6, "CDT": -5, "EST": -5, "EDT": -4, "GMT": 0, "UTC": 0}[strings.ToUpper(strings.TrimSpace(zone))]
	t, err := time.ParseInLocation("2006-01-02 15:04:05", date+" "+clock, time.FixedZone(zone, off*3600))
	if err != nil {
		if t, err = time.ParseInLocation("2006-01-02 15:04", date+" "+clock, time.FixedZone(zone, off*3600)); err != nil {
			return date, ""
		}
	}
	ny, err := time.LoadLocation("America/New_York")
	if !ok || err != nil {
		return date, t.Format("15:04:05")
	}
	t = t.In(ny)
	return t.Format(DateFmt), t.Format("15:04:05")
}

// paypalPairs runs over a whole file: a hold and its release cancel out, so both are left out (an open hold
// stays: PayPal counts it in the balance). Refunds and reversals are linked to the payment they undo.
func paypalPairs(rows []ImportRow) {
	var holds []int
	for i := range rows {
		r := &rows[i]
		if r.Skip != "" {
			continue
		}
		switch {
		case paypalHold.MatchString(r.TxnType) && r.AmountCents < 0:
			holds = append(holds, i)
			r.Notes = joinNote(r.Notes, "PayPal hold, not released yet")
		case paypalRelease.MatchString(r.TxnType):
			found := false
			for k, h := range holds {
				if rows[h].AmountCents == -r.AmountCents {
					rows[h].Skip, rows[h].Stale = "PayPal hold, released later in the file", true
					r.Skip, r.Stale = "PayPal hold release", true
					holds = append(holds[:k], holds[k+1:]...)
					found = true
					break
				}
			}
			if !found {
				r.Release = true // its hold came in an earlier file: CommitImport removes it
			}
		}
	}
	kept := map[string]bool{}
	for _, r := range rows {
		if r.Skip == "" {
			kept[r.ExternalID] = true
		}
	}
	for i := range rows { // an id can be on a row that moved money and on one that did not: keep the saved one
		if rows[i].Stale && kept[rows[i].ExternalID] {
			rows[i].Stale = false
		}
	}
	for i := range rows {
		r := &rows[i]
		if r.Skip != "" || r.Release || paypalHold.MatchString(r.TxnType) || !paypalRefund.MatchString(r.TxnType) {
			continue
		}
		if r.RefID != "" { // business download: the file names the payment
			for j := range rows {
				if rows[j].ExternalID == r.RefID && j != i {
					linkReversal(&rows[j], r)
				}
			}
			if r.Reversal == "" {
				r.Reversal = "Refund or reversal of " + r.RefID
			}
			continue
		}
		for j := i - 1; j >= 0; j-- {
			o := &rows[j]
			if o.Skip != "" || o.Reversal != "" || o.AmountCents != -r.AmountCents {
				continue
			}
			if strings.EqualFold(o.Payee, r.Payee) || (strings.Contains(strings.ToLower(r.TxnType), "deposit") && strings.Contains(strings.ToLower(o.TxnType), "deposit")) {
				r.RefID = o.ExternalID
				linkReversal(o, r)
				break
			}
		}
		if r.RefID == "" {
			r.NeedRef = true
			r.Reversal = r.TxnType
		}
	}
}

// linkReversal writes the note on both rows.
func linkReversal(orig, rev *ImportRow) {
	orig.Reversal = "Reversed on " + rev.Date + " by " + rev.ExternalID + " (" + rev.TxnType + ")"
	rev.Reversal = rev.TxnType + " of " + orig.ExternalID + " from " + orig.Date
	if rev.Guess == "" {
		rev.Guess = orig.Guess
	}
}

// categoryWords: payee words that point to a category. First match wins, so the more exact ones come first.
var categoryWords = []struct{ cat, words string }{
	{"Groceries", "doordash aldi|doordash dollargen|doordash target|doordash winn|instacart"},
	{"Dining", "365 vend|doordash|grubhub|uber eats|ubereats|wendy|mcdonald|culver|chick-fil-a|chickfila|burger king|32 market|taco bell|starbucks|subway|dunkin|pizza|domino|papa john|popeyes|kfc|sonic|arby|five guys|dairy queen|panera|chipotle|waffle house|ihop|denny"},
	{"Groceries", "aldi|wm supercenter|wal-mart|walmart|publix|winn-dixie|winn dixie|dollar general|dollargen|kroger|sam's club|costco|food lion|save a lot"},
	{"Utilities", "straighttalk|straight talk|duke energy|fpl|water|electric|comcast|xfinity|spectrum|t-mobile|verizon|at&t|talkatone"},
	{"Insurance", "geico|progressive|state farm|allstate"},
	{"Housing", "storage unit|apartments"},
	{"Transportation", "shell|wawa|exxon|chevron|circle k|racetrac|sunoco|7-eleven|marathon|citgo|uber|lyft|sunpass|epass|parking"},
	{"Kids", "seminole county public|scholastic|school"},
	{"Debt", "kikoff|moneylion|amscot|e-complish|smartpay|affirm|klarna|afterpay|sezzle"},
	{"Health", "pharmacy|cvs|walgreens|doctor|dental|medical"},
	{"Entertainment", "steam|playstation|nintendo|roblox|minecraft|ticketmaster|amc|regal|twitch"},
	{"Subscriptions", "apple.com/bill|apple services|itunes|xbox|microsoft|patreon|netflix|amazon prime|prime video|amazon kids|proton|google|cloudflare|spotify|hulu|disney|pandora|roku|1password|torbox|icloud|openai|anthropic|claude|youtube|paramount|peacock|max.com|hbo|audible|crunchyroll|usenet|newshosting|opencode|polar"},
}

// guessCategory picks a category from the payee text, or "".
func guessCategory(text string) string {
	t := strings.ToLower(text)
	for _, c := range categoryWords {
		for _, w := range strings.Split(c.words, "|") {
			if strings.Contains(t, w) {
				return c.cat
			}
		}
	}
	return ""
}
