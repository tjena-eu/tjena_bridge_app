package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	qOwner = "@alice:example.com"
	qBot   = "@wa07bot:example.com"
	qGhost = "@wa07_4917012345:example.com"
	qRoom  = "!new:example.com"
	qMgmt  = "!mgmt:example.com"
	qAS    = "bridge-token"
	qDP    = "alice-device-token"
)

// fakeUpstream records what reaches Synapse.
type fakeUpstream struct {
	mu   sync.Mutex
	seen []string
}

func (f *fakeUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.seen = append(f.seen, r.Method+" "+r.URL.Path)
	f.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/createRoom") {
		writeJSON(w, map[string]string{"room_id": qRoom})
		return
	}
	writeJSON(w, map[string]string{"event_id": "$real"})
}

func (f *fakeUpstream) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

type quietEnv struct {
	t   *testing.T
	q   *quietRooms
	up  *fakeUpstream
	h   http.Handler
	now time.Time
}

func newQuietEnv(t *testing.T, path string) *quietEnv {
	e := &quietEnv{t: t, up: &fakeUpstream{}, now: time.Unix(1_800_000_000, 0)}
	e.q = newQuietRooms(path, qAS, func(u string) bool { return u == qOwner })
	e.q.now = func() time.Time { return e.now }
	e.h = e.q.wrap(e.up)
	return e
}

// do sends a request as an appservice user ("" = double puppet).
func (e *quietEnv) do(method, path, asUser, body string) map[string]any {
	e.t.Helper()
	u := "/_matrix/client/v3" + path
	if asUser != "" {
		u += "?user_id=" + asUser
	}
	req := httptest.NewRequest(method, u, strings.NewReader(body))
	if asUser != "" {
		req.Header.Set("Authorization", "Bearer "+qAS)
	} else {
		req.Header.Set("Authorization", "Bearer "+qDP)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("%s %s: HTTP %d", method, path, rec.Code)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

const portalCreate = `{"preset":"private_chat","initial_state":[{"type":"m.bridge","state_key":"x","content":{}}]}`

// createPortal: what bridgev2 does for a new chat on Synapse.
func (e *quietEnv) createPortal() {
	e.do("POST", "/createRoom", qBot, portalCreate)
	e.do("PUT", "/rooms/"+qRoom+"/state/m.room.member/"+qGhost, qGhost, `{"membership":"join"}`)
	e.do("PUT", "/rooms/"+qRoom+"/state/m.room.member/"+qOwner, qBot, `{"membership":"invite","fi.mau.will_auto_accept":true}`)
	e.do("PUT", "/rooms/"+qRoom+"/state/m.room.member/"+qOwner, "", `{"membership":"join"}`)
	e.do("POST", "/rooms/"+qRoom+"/join", "", `{}`)
}

func has(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestSystemEventChatStaysHidden(t *testing.T) {
	e := newQuietEnv(t, "")
	e.createPortal()
	// A group change: names and members, no message.
	e.do("PUT", "/rooms/"+qRoom+"/state/m.room.name/", qBot, `{"name":"Family"}`)
	// The bridge's own notice doesn't count either.
	e.do("PUT", "/rooms/"+qRoom+"/send/m.room.encrypted/t1", qBot, `{}`)

	got := e.up.got()
	if has(got, "PUT /_matrix/client/v3/rooms/"+qRoom+"/state/m.room.member/"+qOwner) || has(got, "POST /_matrix/client/v3/rooms/"+qRoom+"/join") {
		t.Fatalf("the user was put into a chat without messages: %v", got)
	}
	if !has(got, "PUT /_matrix/client/v3/rooms/"+qRoom+"/state/m.room.member/"+qGhost) {
		t.Fatalf("ghost join should pass: %v", got)
	}
	if e.q.count() != 1 {
		t.Fatalf("room should still be quiet")
	}
}

func TestFirstMessageRevealsInOrder(t *testing.T) {
	e := newQuietEnv(t, "")
	e.createPortal()
	before := len(e.up.got())
	e.do("PUT", "/rooms/"+qRoom+"/send/m.room.encrypted/t1", qGhost, `{"ciphertext":"x"}`)
	got := e.up.got()[before:]
	want := []string{
		"PUT /_matrix/client/v3/rooms/" + qRoom + "/state/m.room.member/" + qOwner, // invite
		"PUT /_matrix/client/v3/rooms/" + qRoom + "/state/m.room.member/" + qOwner, // join
		"POST /_matrix/client/v3/rooms/" + qRoom + "/join",
		"PUT /_matrix/client/v3/rooms/" + qRoom + "/send/m.room.encrypted/t1",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if e.q.count() != 0 {
		t.Fatal("room should be revealed")
	}
	// Afterwards everything passes straight through.
	e.do("PUT", "/rooms/"+qRoom+"/state/m.room.member/"+qOwner, qBot, `{"membership":"invite"}`)
	if last := e.up.got()[len(e.up.got())-1]; !strings.Contains(last, qOwner) {
		t.Fatalf("not passed through after reveal: %s", last)
	}
}

func TestOwnMessageFromPhoneReveals(t *testing.T) {
	e := newQuietEnv(t, "")
	e.createPortal()
	e.do("PUT", "/rooms/"+qRoom+"/send/m.room.message/t1", "", `{"msgtype":"m.text","body":"hi"}`)
	if e.q.count() != 0 {
		t.Fatal("own message should reveal the chat")
	}
}

func TestStartChatShowsAtOnce(t *testing.T) {
	e := newQuietEnv(t, "")
	e.createPortal()
	e.now = e.now.Add(2 * time.Second)
	before := len(e.up.got())
	// The bot answers "Created chat with …" in the user's bridge chat.
	e.do("PUT", "/rooms/"+qMgmt+"/send/m.room.encrypted/r1", qBot, `{}`)
	got := e.up.got()[before:]
	if len(got) != 4 || !strings.HasSuffix(got[3], qMgmt+"/send/m.room.encrypted/r1") {
		t.Fatalf("invite and join must go out before the bot's reply: %v", got)
	}
	if e.q.count() != 0 {
		t.Fatal("start-chat room should be revealed")
	}
}

func TestLateBotReplyDoesNotReveal(t *testing.T) {
	e := newQuietEnv(t, "")
	e.createPortal()
	e.now = e.now.Add(startChatWindow + time.Second)
	e.do("PUT", "/rooms/"+qMgmt+"/send/m.room.encrypted/r1", qBot, `{}`)
	e.do("PUT", "/rooms/!other:example.com/send/m.room.encrypted/r2", qGhost, `{}`)
	if e.q.count() != 1 {
		t.Fatal("unrelated messages must not reveal the room")
	}
}

func TestNotQuiet(t *testing.T) {
	for name, body := range map[string]string{
		"space":        `{"creation_content":{"type":"m.space"},"initial_state":[{"type":"m.bridge"}]}`,
		"invites user": `{"invite":["` + qOwner + `"],"initial_state":[{"type":"m.bridge"}]}`,
		"no bridge":    `{"preset":"private_chat"}`,
	} {
		e := newQuietEnv(t, "")
		e.do("POST", "/createRoom", qBot, body)
		if e.q.count() != 0 {
			t.Errorf("%s: should not be quiet", name)
		}
	}
	// Created by the user's own token (double puppet): not the bridge's portal.
	e := newQuietEnv(t, "")
	e.do("POST", "/createRoom", "", portalCreate)
	if e.q.count() != 0 {
		t.Error("double-puppet createRoom should not be quiet")
	}
}

func TestLeaveBeforeRevealAndBotLeaves(t *testing.T) {
	e := newQuietEnv(t, "")
	e.createPortal()
	// Logging out kicks the user, who never got in: answered here, not sent.
	e.do("PUT", "/rooms/"+qRoom+"/state/m.room.member/"+qOwner, qBot, `{"membership":"leave"}`)
	if r := e.q.get(qRoom); r == nil || len(r.Held) != 1 { // only the dp /join without a user is left
		t.Fatalf("held after kick: %+v", r)
	}
	e.do("POST", "/rooms/"+qRoom+"/leave", qBot, `{}`)
	if e.q.count() != 0 {
		t.Fatal("room should be forgotten when the bot leaves")
	}
}

func TestQuietRoomsSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quiet-rooms.json")
	e := newQuietEnv(t, path)
	e.createPortal()

	e2 := newQuietEnv(t, path)
	r := e2.q.get(qRoom)
	if r == nil || len(r.Held) != 3 || r.Bot != qBot {
		t.Fatalf("after restart: %+v", r)
	}
	e2.do("PUT", "/rooms/"+qRoom+"/send/m.room.message/t1", qGhost, `{}`)
	if n := len(e2.up.got()); n != 4 {
		t.Fatalf("replay after restart: %v", e2.up.got())
	}
}
