package core

import (
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Assistant ("agent") tokens let a helper such as JARVIS read a short daily summary and add one-off
// calendar reminders, and nothing else. The web layer enforces the route list; this file holds the data side.

// AgentBill is an unpaid bill in the assistant summary (no account or balance data).
type AgentBill struct {
	Name        string `json:"name"`
	Date        string `json:"date"`
	AmountCents int64  `json:"amount_cents"`
	Autopay     bool   `json:"autopay"`
	Overdue     bool   `json:"overdue"`
}

// AgentEvent is one calendar item today or tomorrow.
type AgentEvent struct {
	Title    string `json:"title"`
	Start    string `json:"start"`
	AllDay   bool   `json:"all_day"`
	Location string `json:"location"`
}

// AgentTodo is an open to-do item due by tomorrow.
type AgentTodo struct {
	Text    string `json:"text"`
	DueDate string `json:"due_date"`
	List    string `json:"list"`
	Overdue bool   `json:"overdue"`
}

// AgentBrief is everything an assistant token may read.
type AgentBrief struct {
	Today  string       `json:"today"`
	Unread int          `json:"unread"`
	Events []AgentEvent `json:"events"`
	Bills  []AgentBill  `json:"bills"`
	Todos  []AgentTodo  `json:"todos"`
}

// AgentBriefFor builds the summary: events today and tomorrow, unpaid bills that are overdue or due in the
// next 7 days (money roles only), and open to-do items due by tomorrow.
func (s *Store) AgentBriefFor(u *User) (*AgentBrief, error) {
	now := s.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	tomorrow := today.AddDate(0, 0, 1)
	out := &AgentBrief{Today: today.Format(DateFmt), Unread: s.UnreadCount(u.ID), Events: []AgentEvent{}, Bills: []AgentBill{}, Todos: []AgentTodo{}}
	occ, err := s.Calendar(u, today, tomorrow, false)
	if err != nil {
		return nil, err
	}
	for _, o := range occ {
		out.Events = append(out.Events, AgentEvent{Title: o.Title, Start: o.Start, AllDay: o.AllDay, Location: o.Location})
	}
	if u.CanFinance() {
		dues, err := s.BillDues(u.ID, today.AddDate(0, 0, -60), today.AddDate(0, 0, 7))
		if err != nil {
			return nil, err
		}
		for _, d := range dues {
			if !d.Paid && (d.Overdue || d.Date >= out.Today) {
				out.Bills = append(out.Bills, AgentBill{Name: d.Name, Date: d.Date, AmountCents: d.AmountCents, Autopay: d.Autopay, Overdue: d.Overdue})
			}
		}
	}
	rows, err := s.DB.Query(`SELECT i.text, i.due_date, l.name FROM list_items i JOIN lists l ON l.id=i.list_id
		WHERE l.kind='todo' AND i.done=0 AND i.due_date<>'' AND i.due_date<=? AND (l.private=0 OR l.owner_id=?)
		ORDER BY i.due_date, i.id LIMIT 50`, tomorrow.Format(DateFmt), u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t AgentTodo
		if err := rows.Scan(&t.Text, &t.DueDate, &t.List); err != nil {
			return nil, err
		}
		t.Overdue = t.DueDate < out.Today
		out.Todos = append(out.Todos, t)
	}
	return out, rows.Err()
}

// AgentEventIn is what an assistant token may send to add a reminder.
type AgentEventIn struct {
	Title         string `json:"title"`
	Start         string `json:"start"` // "2006-01-02T15:04" or "2006-01-02" (all day)
	RemindMinutes *int   `json:"remind_minutes"`
}

// MaxAgentTitle is the longest title an assistant may set.
const MaxAgentTitle = 120

// AgentAddEvent adds a one-off private event owned by uid. The server chooses everything except the title,
// the start and the reminder: no repeats, no members, no location or notes from the caller.
func (s *Store) AgentAddEvent(uid int64, in AgentEventIn) (*Event, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return nil, errors.New("title is required")
	}
	if len([]rune(title)) > MaxAgentTitle {
		return nil, errors.New("title is too long")
	}
	for _, r := range title {
		if unicode.IsControl(r) {
			return nil, errors.New("title has control characters")
		}
	}
	e := &Event{Title: title, Kind: "appointment", Freq: "none", Interval: 1, Private: true,
		Members: strconv.FormatInt(uid, 10), Notes: "Added by assistant"}
	st := strings.TrimSpace(in.Start)
	switch {
	case len(st) == len(DateFmt):
		e.AllDay = true
	case len(st) == len(DateTimeFmt):
	default:
		return nil, errors.New("start must be YYYY-MM-DD or YYYY-MM-DDTHH:MM")
	}
	t, err := ParseLocal(st)
	if err != nil {
		return nil, errors.New("start must be YYYY-MM-DD or YYYY-MM-DDTHH:MM")
	}
	now := s.Now()
	if t.Before(now.AddDate(0, 0, -1)) || t.After(now.AddDate(2, 0, 0)) {
		return nil, errors.New("start must be between yesterday and two years from now")
	}
	e.Start = st
	if in.RemindMinutes != nil {
		m := *in.RemindMinutes
		if m < 0 || m > 7*24*60 {
			return nil, errors.New("remind_minutes must be 0-10080")
		}
		e.RemindMinutes = strconv.Itoa(m)
	}
	if err := s.SaveEvent(uid, e); err != nil {
		return nil, err
	}
	return e, nil
}

// NewAgentToken replaces the user's assistant token: older ones stop working.
func (s *Store) NewAgentToken(userID int64, label string) (string, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		label = "Assistant"
	}
	if len([]rune(label)) > 40 {
		return "", errors.New("label is too long")
	}
	if _, err := s.DB.Exec(`DELETE FROM sessions WHERE user_id=? AND kind='agent'`, userID); err != nil {
		return "", err
	}
	return s.NewSession(userID, "agent", label)
}
