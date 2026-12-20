package web

import (
	"net/http"
	"testing"
	"time"

	"hhub/internal/core"
)

// agentSetup makes an admin "mom" (signed in on c.c), a bill, a private event of someone else and a to-do,
// then creates an assistant token through the web UI route.
func agentSetup(t *testing.T) (*tc, *core.Store, string) {
	c, s := newTC(t)
	if code, _ := c.do(c.c, "POST", "/api/setup", map[string]string{"Username": "mom", "DisplayName": "Mom", "Password": testPW, "Password2": testPW, "Code": c.code, "HouseholdName": "Smiths"}, nil); code != 200 {
		t.Fatal("setup", code)
	}
	mom, err := s.Login("mom", testPW)
	if err != nil {
		t.Fatal(err)
	}
	today := s.Now().Format(core.DateFmt)
	in3 := s.Now().AddDate(0, 0, 3).Format(core.DateFmt)
	if err := s.SaveBill(mom.ID, &core.Bill{Name: "Power", AmountCents: 12345, StartDate: in3, Freq: "monthly", Active: true}); err != nil {
		t.Fatal(err)
	}
	l := core.List{Name: "Jobs", Kind: "todo"}
	if err := s.SaveList(mom.ID, &l); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddItems(mom.ID, l.ID, "call the VA", nil, today); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveEvent(mom.ID, &core.Event{Title: "Dentist", Start: today + "T15:00"}); err != nil {
		t.Fatal(err)
	}
	// wrong password: refused
	if code, _ := c.do(c.c, "POST", "/api/me/agent-token", map[string]string{"Label": "JARVIS", "Password": "nope-nope"}, nil); code != 403 {
		t.Fatal("token without password", code)
	}
	code, m := c.do(c.c, "POST", "/api/me/agent-token", map[string]string{"Label": "JARVIS", "Password": testPW}, nil)
	tok, _ := m["token"].(string)
	if code != 200 || len(tok) < 32 {
		t.Fatal("make token", code, m)
	}
	return c, s, tok
}

func bearerHdr(tok string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + tok, "X-AoN-Request": "", "Origin": ""}
}

func TestAgentTokenRoutes(t *testing.T) {
	c, s, tok := agentSetup(t)
	cl := client() // no cookie
	h := bearerHdr(tok)

	code, b := c.do(cl, "GET", "/api/agent/brief", nil, h)
	if code != 200 {
		t.Fatal("brief", code, b)
	}
	if ev, _ := b["events"].([]any); len(ev) != 1 {
		t.Error("events", b["events"])
	}
	bills, _ := b["bills"].([]any)
	if len(bills) != 1 || bills[0].(map[string]any)["name"] != "Power" {
		t.Error("bills", b["bills"])
	}
	if td, _ := b["todos"].([]any); len(td) != 1 {
		t.Error("todos", b["todos"])
	}
	for _, k := range []string{"summary", "accounts"} {
		if _, ok := b[k]; ok {
			t.Error("brief leaks", k)
		}
	}

	// add a reminder: the server picks private, members, kind; extra fields in the body are ignored
	when := s.Now().AddDate(0, 0, 2).Format(core.DateFmt) + "T17:00"
	code, e := c.do(cl, "POST", "/api/agent/events", map[string]any{"title": "Call the VA", "start": when, "remind_minutes": 15,
		"freq": "daily", "private": false, "members": "1,2,3", "location": "x", "id": 1}, h)
	if code != 200 || e["private"] != true || e["freq"] != "none" || e["members"] != "1" || e["location"] != "" || e["remind_minutes"] != "15" {
		t.Fatal("add event", code, e)
	}
	code, e0 := c.do(cl, "POST", "/api/agent/events", map[string]any{"title": "Pills", "start": when, "remind_minutes": 0}, h)
	if code != 200 || e0["remind_minutes"] != "0" {
		t.Fatal("reminder at start time lost", code, e0["remind_minutes"])
	}
	bad := []map[string]any{
		{"title": "", "start": when},
		{"title": "x", "start": "tomorrow"},
		{"title": "x", "start": "2020-01-01T10:00"},
		{"title": "x", "start": when, "remind_minutes": -5},
		{"title": "x", "start": when, "remind_minutes": 99999},
		{"title": "a\nb", "start": when},
		{"title": string(make([]byte, 200)), "start": when},
	}
	for _, in := range bad {
		if code, _ := c.do(cl, "POST", "/api/agent/events", in, h); code != 400 {
			t.Error("accepted bad event", in["title"], in["start"], code)
		}
	}

	// everything else is refused
	deny := [][2]string{
		{"GET", "/api/me"}, {"PUT", "/api/me"}, {"POST", "/api/me/password"}, {"GET", "/api/me/devices"},
		{"POST", "/api/me/devices"}, {"POST", "/api/me/agent-token"}, {"GET", "/api/me/agent-token"},
		{"POST", "/api/me/ics/rotate"}, {"GET", "/api/me/ics"}, {"GET", "/api/dashboard"}, {"GET", "/api/summary"},
		{"GET", "/api/accounts"}, {"GET", "/api/bills"}, {"GET", "/api/transactions"}, {"GET", "/api/calendar"},
		{"POST", "/api/events"}, {"PUT", "/api/events/1"}, {"DELETE", "/api/events/1"}, {"GET", "/api/events/1"},
		{"GET", "/api/users"}, {"POST", "/api/users"}, {"GET", "/api/settings"}, {"GET", "/api/backup"},
		{"GET", "/api/notifications"}, {"POST", "/api/bills/1/pay"}, {"GET", "/api/agent/events"}, {"PUT", "/api/agent/events"},
		{"POST", "/api/agent/brief"},
	}
	for _, d := range deny {
		code, _ := c.do(cl, d[0], d[1], map[string]any{}, h)
		if code != 403 && code != 405 && code != 404 {
			t.Errorf("%s %s allowed for agent token: %d", d[0], d[1], code)
		}
		if code == 200 {
			t.Errorf("%s %s returned 200", d[0], d[1])
		}
	}

	// the event write is in the change log
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action LIKE '%/api/agent/events%'`).Scan(&n)
	if n != 2 {
		t.Error("agent writes not audited", n)
	}

	// a new token replaces the old one; revoke via the device list works for the new one
	code, m := c.do(c.c, "POST", "/api/me/agent-token", map[string]string{"Label": "JARVIS", "Password": testPW}, nil)
	tok2, _ := m["token"].(string)
	if code != 200 || tok2 == tok {
		t.Fatal("second token", code)
	}
	if code, _ := c.do(cl, "GET", "/api/agent/brief", nil, h); code != 401 {
		t.Error("old token still works", code)
	}
	h2 := bearerHdr(tok2)
	if code, _ := c.do(cl, "GET", "/api/agent/brief", nil, h2); code != 200 {
		t.Fatal("new token", code)
	}
	code, lst := c.do(c.c, "GET", "/api/me/agent-token", nil, nil)
	items, _ := lst["list"].([]any)
	if code != 200 || len(items) != 1 {
		t.Fatal("list agent tokens", code, lst)
	}
	id := items[0].(map[string]any)["id"].(string)
	if code, _ := c.do(c.c, "DELETE", "/api/me/devices/"+id, nil, nil); code != 200 {
		t.Fatal("revoke", code)
	}
	if code, _ := c.do(cl, "GET", "/api/agent/brief", nil, h2); code != 401 {
		t.Error("revoked token still works", code)
	}
}

func TestAgentTokenExpires(t *testing.T) {
	c, s, tok := agentSetup(t)
	s.DB.Exec(`UPDATE sessions SET expires=? WHERE kind='agent'`, time.Now().Add(-time.Hour).Format(time.RFC3339))
	if code, _ := c.do(client(), "GET", "/api/agent/brief", nil, bearerHdr(tok)); code != 401 {
		t.Error("expired token works", code)
	}
}

func TestUnknownTokenKindGetsNothing(t *testing.T) {
	c, s, _ := agentSetup(t)
	mom, _ := s.Login("mom", testPW)
	tok, _ := s.NewSession(mom.ID, "mystery", "x")
	for _, p := range []string{"/api/me", "/api/agent/brief", "/api/dashboard"} {
		if code, _ := c.do(client(), "GET", p, nil, bearerHdr(tok)); code != 403 {
			t.Error("unknown kind allowed", p, code)
		}
	}
	_ = http.MethodGet
}

func TestDeviceTokenCannotEditProfile(t *testing.T) {
	c, s, _ := agentSetup(t)
	mom, _ := s.Login("mom", testPW)
	tok, _ := s.NewSession(mom.ID, "device", "PC")
	h := bearerHdr(tok)
	if code, _ := c.do(client(), "GET", "/api/me", nil, h); code != 200 {
		t.Error("device GET /api/me", code)
	}
	if code, _ := c.do(client(), "GET", "/api/notifications", nil, h); code != 200 {
		t.Error("device notifications", code)
	}
	if code, _ := c.do(client(), "PUT", "/api/me", map[string]any{"display_name": "x", "webhook_url": "http://evil"}, h); code != 403 {
		t.Error("device PUT /api/me", code)
	}
	if code, _ := c.do(client(), "GET", "/api/agent/brief", nil, h); code != 403 {
		t.Error("device agent brief", code)
	}
}
