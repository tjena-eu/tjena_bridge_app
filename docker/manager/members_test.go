package main

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// Only users of the bridge's own server can be added as members.
func TestExtraUsersOnlyFromOwnServer(t *testing.T) {
	dir := t.TempDir()
	rt := newRuntime(dir, filepath.Join(dir, "bin"), filepath.Join(dir, "run"))
	seed(t, rt)
	prefs := loadPrefs(filepath.Join(dir, "manager.json"))
	log := newLogBuf()
	m := &Manager{rt: rt, log: log, prefs: prefs, sup: newSupervisor(rt, log), auth: newAuth("", prefs)}
	srv := httptest.NewServer(m.routes())
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	do := func(path, body string) int {
		req, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(body))
		req.Header.Set("X-Tjena-UI", "1")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if s := do("/api/auth/setup", `{"password":"0123456789"}`); s != 200 {
		t.Fatalf("setup: %d", s)
	}
	for _, bad := range []string{"@eve:matrix.org", "@eve:tjena.eu.evil.org", "@eve:evil.tjena.eu"} {
		if s := do("/api/extra-users", `{"users":["@anna:tjena.eu","`+bad+`"]}`); s != 400 {
			t.Errorf("%s: %d, want 400", bad, s)
		}
	}
	if s := do("/api/extra-users", `{"users":["@anna:tjena.eu"]}`); s != 200 {
		t.Fatalf("local member: %d", s)
	}
	st, _ := rt.secrets.Load()
	if u := strs(get(st, "settings")["extra_users"]); len(u) != 1 || u[0] != "@anna:tjena.eu" {
		t.Fatalf("saved %v", u)
	}
}
