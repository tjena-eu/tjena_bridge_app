package main

import (
	"database/sql"
	"path/filepath"
	"sync"
	"testing"

	"github.com/rs/zerolog"
)

const (
	alice = "@alice:example.com" // bridge owner
	bob   = "@bob:example.com"   // member
	carol = "@carol:example.com" // member without accounts
)

// Accounts: 491111 alice, 492222 bob, 493333 not in the bridge (yet).
func testOwners() *Owners {
	o := newOwners(alice, "", zerolog.Nop())
	o.load = func() (map[string]string, error) {
		return map[string]string{"491111": alice, "492222": bob}, nil
	}
	return o
}

func TestReadLogins(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bridge.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE user_login (bridge_id TEXT, id TEXT, user_mxid TEXT, remote_name TEXT)`,
		`INSERT INTO user_login VALUES ('wa','491111','` + alice + `','A'), ('wa','492222','` + bob + `','B')`,
	} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	m, err := readLogins(path)
	if err != nil || m["491111"] != alice || m["492222"] != bob || len(m) != 2 {
		t.Fatalf("got %v, %v", m, err)
	}
	if m, err := readLogins(""); err != nil || len(m) != 0 {
		t.Fatal("no database must mean no logins")
	}
	// A missing table keeps the last known state (here: empty), everything is the owner's.
	o := newOwners(alice, filepath.Join(t.TempDir(), "missing.db"), zerolog.Nop())
	if o.UserOf("492222") != alice {
		t.Fatal("unknown account must be the owner's")
	}
}

func TestOwnersRules(t *testing.T) {
	o := testOwners()
	for _, c := range []struct {
		user, acct string
		ok         bool
	}{
		{alice, "491111", true}, {alice, "492222", true}, {alice, "493333", true}, // admin: all
		{"", "492222", true}, // older gateway: only the owner connects
		{bob, "492222", true}, {bob, "+49 2222", true},
		{bob, "491111", false}, {bob, "493333", false}, // not his; unknown = owner's
		{carol, "492222", false}, {carol, "491111", false},
	} {
		if got := o.MayUse(c.user, c.acct); got != c.ok {
			t.Errorf("MayUse(%s, %s) = %v", c.user, c.acct, got)
		}
	}
	if u := o.UserOf("493333"); u != alice {
		t.Errorf("unknown account belongs to %s", u)
	}
	if got := o.Users([]string{"491111", "492222", "493333"}); len(got) != 2 || got[0] != alice || got[1] != bob {
		t.Errorf("users %v", got)
	}
	st := WAStatus{Accounts: []AccountStatus{{Phone: "491111"}, {Phone: "492222"}, {Phone: "493333"}}}
	if f := o.filterStatus(bob, st); len(f.Accounts) != 1 || f.Accounts[0].Phone != "492222" || f.Accounts[0].User != bob {
		t.Errorf("bob's status %+v", f)
	}
	if f := o.filterStatus(carol, st); len(f.Accounts) != 0 {
		t.Errorf("carol's status %+v", f)
	}
	if f := o.filterStatus(alice, st); len(f.Accounts) != 3 {
		t.Errorf("alice's status %+v", f)
	}
}

func TestCallAccount(t *testing.T) {
	d := &Daemon{owners: testOwners()}
	linked := func() []string { return []string{"491111", "492222"} }
	if a, err := d.callAccount(bob, "", linked); err != nil || a != "492222" {
		t.Fatalf("bob without choice: %q %v", a, err)
	}
	if _, err := d.callAccount(bob, "491111", linked); err == nil {
		t.Fatal("bob may call from alice's account")
	}
	if _, err := d.callAccount(carol, "", linked); err == nil {
		t.Fatal("carol has no account")
	}
	if a, err := d.callAccount(alice, "492222", linked); err != nil || a != "492222" {
		t.Fatal("admin may use any account")
	}
	if a, err := d.callAccount(alice, "", linked); err != nil || a != "" {
		t.Fatal("admin without choice: left to WA.Account")
	}
}

type sent struct {
	mu   sync.Mutex
	msgs []Msg
}

func (s *sent) add(m Msg) { s.mu.Lock(); s.msgs = append(s.msgs, m); s.mu.Unlock() }
func (s *sent) all() []Msg {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Msg(nil), s.msgs...)
}

func TestRingingOnlyForTheAccountsUser(t *testing.T) {
	m := newManager(zerolog.Nop())
	m.owners = testOwners()
	out := &sent{}
	m.send = out.add
	m.ringing["c-alice"] = &ringing{info: RingInfo{WACallID: "c-alice", Account: "491111"}, user: alice}
	m.ringing["c-bob"] = &ringing{info: RingInfo{WACallID: "c-bob", Account: "492222"}, user: bob}

	if r := m.Ringing(bob); len(r) != 1 || r[0].WACallID != "c-bob" {
		t.Fatalf("bob sees %v", r)
	}
	if r := m.Ringing(carol); len(r) != 0 {
		t.Fatalf("carol sees %v", r)
	}
	if r := m.Ringing(alice); len(r) != 1 || r[0].WACallID != "c-alice" {
		t.Fatalf("alice sees %v (member calls ring only at the member)", r)
	}

	// bob can't reject or answer alice's call; it keeps ringing.
	m.Reject(Msg{Type: "reject", From: "app2", User: bob, WACallID: "c-alice"})
	m.Answer(t.Context(), Msg{Type: "answer", From: "app2", User: bob, ID: "x1", WACallID: "c-alice"})
	if _, ok := m.ringing["c-alice"]; !ok {
		t.Fatal("bob took alice's call")
	}
	msgs := out.all()
	if len(msgs) != 1 || msgs[0].State != "ended" || msgs[0].To != "app2" {
		t.Fatalf("bob should only get a 'no longer ringing' error, got %+v", msgs)
	}
	// carol answering "the only ringing call" (no id) gets none of them.
	m.Answer(t.Context(), Msg{Type: "answer", From: "app3", User: carol, ID: "x2"})
	if len(m.ringing) != 2 {
		t.Fatal("carol took a call")
	}
}

func TestHangupOnlyOwnCalls(t *testing.T) {
	m := newManager(zerolog.Nop())
	m.owners = testOwners()
	m.send = func(Msg) {}
	m.sessions["s1"] = &session{id: "s1", app: "app1", user: alice}
	m.Hangup(Msg{Type: "hangup", From: "app2", User: bob, ID: "s1"})
	if m.sessions["s1"] == nil {
		t.Fatal("bob hung up alice's call")
	}
}

func TestRepliesNameTheAppsUser(t *testing.T) {
	out := &sent{}
	d := &Daemon{owners: testOwners(), appUsers: map[string]string{}, out: out.add}
	d.mgr = newManager(zerolog.Nop())
	d.mgr.owners = d.owners
	d.mgr.send = d.send
	// bob's app asks for a call from alice's account: refused, addressed to bob only.
	d.onMessage(Msg{Type: "call", From: "app7", User: bob, ID: "c1", Account: "491111", Target: "x"})
	msgs := out.all()
	if len(msgs) != 1 || msgs[0].To != "app7" || msgs[0].ToUser != bob || msgs[0].State != "ended" {
		t.Fatalf("got %+v", msgs)
	}
	d.onMessage(Msg{Type: "app_gone", From: "app7", User: bob})
	if _, ok := d.appUsers["app7"]; ok {
		t.Fatal("app user not forgotten")
	}
}
