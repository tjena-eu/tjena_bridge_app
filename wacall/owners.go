package main

// Who may use which calls device. A bridge can have several tjena users: the
// owner (bridge admin) and members the owner added. Each WhatsApp account in
// the bridge belongs to one of them; the bridge records that in its own
// database (user_login: login id = phone digits, user_mxid = tjena user).
//
// The owner may use every account. A member may only call from, answer and
// see the calls of their own accounts. Incoming calls ring only at the
// account's user. A calls device whose account the bridge doesn't know (yet)
// counts as the owner's.
//
// The gateway tells us the user of every app message ("user"). Without it
// (an older gateway, where only the owner can connect) the sender is the owner.

import (
	"database/sql"
	"sort"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

const ownersTTL = 10 * time.Second

type Owners struct {
	owner string
	log   zerolog.Logger
	// load returns login id (phone digits) -> user MXID.
	load func() (map[string]string, error)

	mu     sync.Mutex
	at     time.Time
	byAcct map[string]string
}

func newOwners(owner, bridgeDB string, log zerolog.Logger) *Owners {
	o := &Owners{owner: owner, log: log}
	o.load = func() (map[string]string, error) { return readLogins(bridgeDB) }
	return o
}

// readLogins reads the bridge's logins (read-only; the bridge keeps running).
func readLogins(path string) (map[string]string, error) {
	out := map[string]string{}
	if path == "" {
		return out, nil
	}
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro&_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id, user_mxid FROM user_login`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, user string
		if rows.Scan(&id, &user) == nil && digitsOnly(id) != "" {
			out[digitsOnly(id)] = user
		}
	}
	return out, rows.Err()
}

func (o *Owners) logins() map[string]string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.byAcct == nil || time.Since(o.at) > ownersTTL {
		m, err := o.load()
		if err != nil {
			// Keep the last known state; the bridge may be migrating its database.
			o.log.Debug().Err(err).Msg("read bridge logins")
			if o.byAcct == nil {
				o.byAcct = map[string]string{}
			}
		} else {
			o.byAcct = m
		}
		o.at = time.Now()
	}
	return o.byAcct
}

// Refresh forgets the cached logins (after linking or removing an account).
func (o *Owners) Refresh() {
	o.mu.Lock()
	o.byAcct = nil
	o.mu.Unlock()
}

// IsAdmin: the bridge owner ("" = message from an older gateway, which only
// lets the owner connect).
func (o *Owners) IsAdmin(user string) bool {
	return user == "" || (o.owner != "" && user == o.owner)
}

// UserOf: the tjena user a WhatsApp account belongs to.
func (o *Owners) UserOf(acct string) string {
	if u := o.logins()[digitsOnly(acct)]; u != "" {
		return u
	}
	return o.owner
}

// MayUse: user may call from / answer calls of this account.
func (o *Owners) MayUse(user, acct string) bool {
	return o.IsAdmin(user) || (user != "" && o.UserOf(acct) == user)
}

// Users: everyone who owns a calls account, plus the owner.
func (o *Owners) Users(accounts []string) []string {
	set := map[string]bool{}
	if o.owner != "" {
		set[o.owner] = true
	}
	for _, a := range accounts {
		if u := o.UserOf(a); u != "" {
			set[u] = true
		}
	}
	out := make([]string, 0, len(set))
	for u := range set {
		out = append(out, u)
	}
	sort.Strings(out)
	return out
}

// Usable: the accounts (of those given) the user may use.
func (o *Owners) Usable(user string, accounts []string) []string {
	var out []string
	for _, a := range accounts {
		if o.MayUse(user, a) {
			out = append(out, a)
		}
	}
	return out
}

// filterStatus: the calls status as one user may see it.
func (o *Owners) filterStatus(user string, st WAStatus) WAStatus {
	accts := make([]AccountStatus, 0, len(st.Accounts))
	for _, a := range st.Accounts {
		if o.MayUse(user, a.Phone) {
			a.User = o.UserOf(a.Phone)
			accts = append(accts, a)
		}
	}
	st.Accounts = accts
	return st
}

func phones(st WAStatus) []string {
	out := make([]string, 0, len(st.Accounts))
	for _, a := range st.Accounts {
		out = append(out, a.Phone)
	}
	return out
}
