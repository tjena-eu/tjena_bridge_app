package main

// Quiet new chats: a WhatsApp chat only shows up in tjena once something
// worth reading arrives in it.
//
// mautrix-whatsapp creates a Matrix room as soon as anything happens in a
// WhatsApp chat it hasn't bridged yet, including system events like "Anna
// added Ben", a group's new picture or a number change. The user then sees
// a new chat (and gets an invite notification) with nothing in it. We can't
// change mautrix, but all its Matrix requests pass through the relay:
//
//   - The bridge creates a portal room (createRoom with bridge info) without
//     inviting anyone: the room becomes "quiet".
//   - While quiet, the requests that would put a tjena user (owner or member)
//     into it (invite, join, the double puppet's join) are held back and
//     answered as if they had worked. Ghosts and the bot join as usual, and
//     state events (names, avatars, members) go through.
//   - The first message event (text, media, call notice; encrypted or not)
//     sent by someone other than the bot replays the held requests in order
//     and then sends the message: the chat appears with that message, and
//     earlier events in the room are readable as history.
//   - Starting a chat from tjena (`start-chat`) must show the room at once,
//     although there's no message yet: the bot answers in the user's bridge
//     chat right after creating the room, so a bot message in another room
//     shortly after a room was created reveals it.
//
// Encrypted rooms keep working: the bridge believes the user is in the room
// (its requests "succeeded"), so it shares room keys with the user's devices
// as usual; to-device messages don't need room membership.
//
// The state lives in quiet-rooms.json next to the observed keys (the bridge's
// data directory), so held invites survive restarts.

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	quietMaxRooms   = 5000             // stop holding new rooms beyond this
	quietMaxBody    = 64 << 10         // larger requests are never held
	startChatWindow = 30 * time.Second // bot reply after createRoom reveals
)

// messageTypes reveal a quiet room when someone other than the bot sends one.
var messageTypes = map[string]bool{
	"m.room.message":                true,
	"m.room.encrypted":              true,
	"m.sticker":                     true,
	"m.poll.start":                  true,
	"org.matrix.msc3381.poll.start": true,
}

type heldReq struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Auth   string `json:"auth"`
	Body   []byte `json:"body,omitempty"`
	User   string `json:"user,omitempty"` // whose membership this is, if known
}

type quietRoom struct {
	Created time.Time `json:"created"`
	Bot     string    `json:"bot"` // the creator (the bridge bot)
	Held    []heldReq `json:"held,omitempty"`

	mu sync.Mutex // held while the room is revealed
}

type quietRooms struct {
	path    string
	asToken string
	isUser  func(string) bool
	now     func() time.Time

	mu    sync.Mutex
	rooms map[string]*quietRoom
}

func newQuietRooms(path, asToken string, isUser func(string) bool) *quietRooms {
	q := &quietRooms{path: path, asToken: asToken, isUser: isUser, now: time.Now, rooms: map[string]*quietRoom{}}
	if path != "" {
		if data, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(data, &q.rooms)
		}
		if q.rooms == nil {
			q.rooms = map[string]*quietRoom{}
		}
	}
	return q
}

// saveLocked writes the state file. q.mu must be held.
func (q *quietRooms) saveLocked() {
	if q.path == "" {
		return
	}
	data, err := json.Marshal(q.rooms)
	if err != nil {
		return
	}
	tmp := q.path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, q.path)
	}
}

func (q *quietRooms) get(room string) *quietRoom {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.rooms[room]
}

// count: number of quiet rooms (for tests and status).
func (q *quietRooms) count() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.rooms)
}

// clientPath splits /_matrix/client/<version>/a/b/c into [a b c].
func clientPath(p string) []string {
	rest, ok := strings.CutPrefix(p, "/_matrix/client/")
	if !ok {
		return nil
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 2 {
		return nil
	}
	return parts[1:]
}

// sender of a request: the appservice user it acts for, or "" with dp=true
// for a double-puppet request (the user's own token).
func (q *quietRooms) sender(req *http.Request) (user string, dp bool) {
	if req.Header.Get("Authorization") == "Bearer "+q.asToken {
		return req.URL.Query().Get("user_id"), false
	}
	return "", true
}

func randomID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (q *quietRooms) wrap(next http.Handler) http.Handler {
	if q == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		parts := clientPath(req.URL.Path)
		if parts == nil || (req.Method != http.MethodPost && req.Method != http.MethodPut) {
			next.ServeHTTP(w, req)
			return
		}
		switch {
		case req.Method == http.MethodPost && len(parts) == 1 && parts[0] == "createRoom":
			q.createRoom(w, req, next)
			return
		case len(parts) >= 3 && parts[0] == "rooms":
			q.roomRequest(w, req, next, parts[1], parts[2:])
			return
		case req.Method == http.MethodPost && len(parts) == 2 && parts[0] == "join":
			q.roomRequest(w, req, next, parts[1], []string{"join"})
			return
		}
		next.ServeHTTP(w, req)
	})
}

func readBody(req *http.Request) ([]byte, bool) {
	if req.Body == nil {
		return nil, true
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, quietMaxBody+1))
	_ = req.Body.Close()
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	return body, err == nil && len(body) <= quietMaxBody
}

// createRoom: a portal room created by the bridge (with bridge info, not a
// space, nobody real invited) becomes quiet.
func (q *quietRooms) createRoom(w http.ResponseWriter, req *http.Request, next http.Handler) {
	user, dp := q.sender(req)
	body, ok := readBody(req)
	if dp || user == "" || !ok || !q.isPortalCreate(body) {
		next.ServeHTTP(w, req)
		return
	}
	rec := &recorder{hdr: http.Header{}}
	next.ServeHTTP(rec, req)
	if rec.code == 0 || rec.code == http.StatusOK {
		var res struct {
			RoomID string `json:"room_id"`
		}
		if json.Unmarshal(rec.body.Bytes(), &res) == nil && res.RoomID != "" {
			q.mu.Lock()
			if len(q.rooms) < quietMaxRooms {
				q.rooms[res.RoomID] = &quietRoom{Created: q.now(), Bot: user}
				q.saveLocked()
			}
			q.mu.Unlock()
		}
	}
	rec.copyTo(w)
}

func (q *quietRooms) isPortalCreate(body []byte) bool {
	var c struct {
		Invite          []string       `json:"invite"`
		CreationContent map[string]any `json:"creation_content"`
		InitialState    []struct {
			Type string `json:"type"`
		} `json:"initial_state"`
	}
	if json.Unmarshal(body, &c) != nil {
		return false
	}
	if t, _ := c.CreationContent["type"].(string); t == "m.space" {
		return false
	}
	for _, u := range c.Invite {
		if q.isUser(u) {
			return false
		}
	}
	for _, s := range c.InitialState {
		if s.Type == "m.bridge" || s.Type == "uk.half-shot.bridge" {
			return true
		}
	}
	return false
}

func (q *quietRooms) roomRequest(w http.ResponseWriter, req *http.Request, next http.Handler, roomID string, rest []string) {
	room := q.get(roomID)
	user, dp := q.sender(req)

	// A bot message in another room (e.g. the start-chat reply) reveals
	// rooms the bot has just created.
	if room == nil {
		if req.Method == http.MethodPut && len(rest) == 3 && rest[0] == "send" && messageTypes[rest[1]] && !dp {
			q.revealRecent(user, next)
		}
		next.ServeHTTP(w, req)
		return
	}

	room.mu.Lock()
	if q.get(roomID) != room { // revealed meanwhile
		room.mu.Unlock()
		next.ServeHTTP(w, req)
		return
	}
	body, ok := readBody(req)
	held := heldReq{Method: req.Method, Path: req.URL.Path, Query: req.URL.RawQuery, Auth: req.Header.Get("Authorization"), Body: body}

	switch {
	case req.Method == http.MethodPut && len(rest) == 3 && rest[0] == "send":
		if messageTypes[rest[1]] && (dp || user != room.Bot) {
			q.reveal(roomID, room, next)
			room.mu.Unlock()
			next.ServeHTTP(w, req)
			return
		}

	case req.Method == http.MethodPost && len(rest) == 1 && rest[0] == "invite" && ok:
		var b struct {
			UserID string `json:"user_id"`
		}
		if json.Unmarshal(body, &b) == nil && q.isUser(b.UserID) {
			held.User = b.UserID
			q.hold(room, held)
			room.mu.Unlock()
			writeJSON(w, map[string]any{})
			return
		}

	case req.Method == http.MethodPost && len(rest) == 1 && rest[0] == "join" && ok:
		if dp || q.isUser(user) {
			held.User = user
			q.hold(room, held)
			room.mu.Unlock()
			writeJSON(w, map[string]string{"room_id": roomID})
			return
		}

	case req.Method == http.MethodPost && len(rest) == 1 && rest[0] == "leave":
		if !dp && user == room.Bot { // the bridge gives up the room
			q.forget(roomID)
		}

	case req.Method == http.MethodPut && len(rest) == 3 && rest[0] == "state" && rest[1] == "m.room.member" && ok:
		target := rest[2]
		if q.isUser(target) {
			var c struct {
				Membership string `json:"membership"`
			}
			_ = json.Unmarshal(body, &c)
			eventID := map[string]string{"event_id": "$tjena-held-" + randomID()}
			switch c.Membership {
			case "invite", "join":
				held.User = target
				q.hold(room, held)
			default: // leave/ban of someone who never got in: just forget them
				q.dropUser(room, target)
			}
			room.mu.Unlock()
			writeJSON(w, eventID)
			return
		}
	}
	room.mu.Unlock()
	next.ServeHTTP(w, req)
}

func (q *quietRooms) hold(room *quietRoom, h heldReq) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, x := range room.Held {
		if x.Method == h.Method && x.Path == h.Path && x.Auth == h.Auth && bytes.Equal(x.Body, h.Body) {
			return
		}
	}
	room.Held = append(room.Held, h)
	q.saveLocked()
}

func (q *quietRooms) dropUser(room *quietRoom, user string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	kept := room.Held[:0]
	for _, h := range room.Held {
		if h.User != user {
			kept = append(kept, h)
		}
	}
	room.Held = kept
	q.saveLocked()
}

func (q *quietRooms) forget(roomID string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.rooms, roomID)
	q.saveLocked()
}

// reveal replays the held requests (room.mu held) and ends the quiet.
func (q *quietRooms) reveal(roomID string, room *quietRoom, next http.Handler) {
	q.mu.Lock()
	held := append([]heldReq(nil), room.Held...)
	delete(q.rooms, roomID)
	q.saveLocked()
	q.mu.Unlock()
	for _, h := range held {
		r, err := http.NewRequest(h.Method, "http://relay"+h.Path+"?"+h.Query, bytes.NewReader(h.Body))
		if err != nil {
			continue
		}
		r.URL.RawQuery = h.Query
		if h.Auth != "" {
			r.Header.Set("Authorization", h.Auth)
		}
		r.Header.Set("Content-Type", "application/json")
		rec := &recorder{hdr: http.Header{}}
		next.ServeHTTP(rec, r)
	}
}

// revealRecent reveals the rooms bot created within startChatWindow.
func (q *quietRooms) revealRecent(bot string, next http.Handler) {
	if bot == "" {
		return
	}
	q.mu.Lock()
	var ids []string
	for id, r := range q.rooms {
		if r.Bot == bot && q.now().Sub(r.Created) < startChatWindow {
			ids = append(ids, id)
		}
	}
	q.mu.Unlock()
	for _, id := range ids {
		room := q.get(id)
		if room == nil {
			continue
		}
		room.mu.Lock()
		if q.get(id) == room {
			q.reveal(id, room, next)
		}
		room.mu.Unlock()
	}
}

// quietPath: quiet-rooms.json next to the observed keys (bridge data dir).
func quietPath(cfg Config) string {
	if cfg.KeysFile == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(cfg.KeysFile), "quiet-rooms.json")
}
