package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"
)

func testRelay(members ...string) *Relay {
	return &Relay{cfg: Config{Owner: "@alice:example.com", Members: members, ASToken: "bridge-token", APISecret: "s"},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), waiters: map[int64]chan reply{}, pace: newPacer()}
}

func TestProvisionQueryActsForOwnerOrMember(t *testing.T) {
	r := testRelay("@bob:example.com")
	for _, c := range []struct {
		in   string
		user string
		ok   bool
	}{
		{"", "@alice:example.com", true},
		{"user_id=@bob:example.com", "@alice:example.com", true}, // user_id from the caller is ignored
		{"as_user=@bob:example.com", "@bob:example.com", true},
		{"as_user=@alice:example.com", "@alice:example.com", true},
		{"as_user=@carol:example.com", "", false},
		{"as_user=@bob:example.com&user_id=@carol:example.com&login_id=1", "@bob:example.com", true},
	} {
		in, _ := url.ParseQuery(c.in)
		q, ok := r.provisionQuery(in)
		if ok != c.ok {
			t.Fatalf("%q: ok=%v", c.in, ok)
		}
		if !ok {
			continue
		}
		if q.Get("user_id") != c.user || q.Has("as_user") || len(q["user_id"]) != 1 {
			t.Fatalf("%q: got %v", c.in, q)
		}
	}
	if q, _ := r.provisionQuery(url.Values{"login_id": {"x"}}); q.Get("login_id") != "x" {
		t.Fatal("other params dropped")
	}
}

func TestProvisionRefusesStrangers(t *testing.T) {
	r := testRelay("@bob:example.com")
	srv := httptest.NewServer(r.routes())
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/relay/provision/v3/whoami?as_user=@carol:example.com", nil)
	req.Header.Set("Authorization", "Bearer s")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("stranger: %d", resp.StatusCode)
	}

	req, _ = http.NewRequest("GET", srv.URL+"/relay/members", nil)
	req.Header.Set("Authorization", "Bearer s")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Owner   string   `json:"owner"`
		Members []string `json:"members"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if body.Owner != "@alice:example.com" || len(body.Members) != 1 || body.Members[0] != "@bob:example.com" {
		t.Fatalf("members: %+v", body)
	}
	req, _ = http.NewRequest("GET", srv.URL+"/relay/members", nil)
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("members without secret: %d", resp.StatusCode)
	}
}

func TestMembersDeduplicated(t *testing.T) {
	r := testRelay("@bob:example.com", "", "@alice:example.com", "@bob:example.com", "@carol:example.com")
	got := r.members()
	if len(got) != 2 || got[0] != "@bob:example.com" || got[1] != "@carol:example.com" {
		t.Fatalf("members: %v", got)
	}
	if r := testRelay(); r.members() == nil {
		t.Fatal("members must be [] not null")
	}
}

func TestReportMembers(t *testing.T) {
	var mu sync.Mutex
	var calls int
	var lastBody, lastAuth string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if req.Method != "PUT" || req.URL.Path != "/provision/v1/members" {
			http.Error(w, "no", 404)
			return
		}
		calls++
		b, _ := io.ReadAll(req.Body)
		lastBody, lastAuth = string(b), req.Header.Get("Authorization")
		if calls == 1 {
			http.Error(w, "busy", 503) // retried
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer gw.Close()
	r := testRelay("@bob:example.com")
	r.cfg.Upstream = gw.URL
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r.reportMembers(ctx, gw.Client())
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 || lastAuth != "Bearer bridge-token" || lastBody != `{"members":["@bob:example.com"]}` {
		t.Fatalf("calls=%d auth=%q body=%s", calls, lastAuth, lastBody)
	}

	// An old gateway (404) is left alone at once.
	old := httptest.NewServer(http.NotFoundHandler())
	defer old.Close()
	r.cfg.Upstream = old.URL
	start := time.Now()
	r.reportMembers(ctx, old.Client())
	if time.Since(start) > time.Second {
		t.Fatal("kept retrying an old gateway")
	}
}

func TestMembersOnlyFromTheOwnersServer(t *testing.T) {
	r := testRelay("@bob:example.com", "@eve:other.org", "@mallory:example.com.evil.org")
	if m := r.members(); len(m) != 1 || m[0] != "@bob:example.com" {
		t.Fatalf("members %v", m)
	}
	if r.isUser("@eve:other.org") {
		t.Fatal("remote user accepted")
	}
	if _, ok := r.provisionQuery(url.Values{"as_user": {"@eve:other.org"}}); ok {
		t.Fatal("remote user may link WhatsApp")
	}
}
