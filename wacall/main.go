// wacall: WhatsApp calls for the tjena personal bridge.
//
// Runs on the bridge phone next to the unmodified mautrix-whatsapp. It links
// its own WhatsApp device (calls only), and bridges calls to the tjena app
// over WebRTC. WhatsApp's call protocol comes from meowcaller (MIT,
// github.com/purpshell/meowcaller); see THIRD_PARTY.md.
//
//	libwacall.so < config.json
//
// The config is read from stdin so the bridge token never touches the disk.
// A small HTTP API on 127.0.0.1 lets the bridge app link and check the device.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/rs/zerolog"
)

var version = "0.1.0"

type Config struct {
	DataDir   string `json:"data_dir"`
	Listen    string `json:"listen"`     // 127.0.0.1:port
	APISecret string `json:"api_secret"` // protects the local API
	Gateway   string `json:"gateway"`    // https://wap.tjena.eu
	Token     string `json:"token"`      // bridge token; authenticates us at the gateway
	LogLevel  string `json:"log_level"`
	// Several tjena users: Owner is the bridge admin, BridgeDB the bridge's
	// database (read-only) that says which user each WhatsApp account
	// belongs to. See owners.go.
	Owner    string `json:"owner"`
	BridgeDB string `json:"bridge_db"`
}

type Daemon struct {
	cfg    Config
	log    zerolog.Logger
	wa     *WA
	sig    *Signal
	mgr    *Manager
	owners *Owners
	out    func(Msg) // to the gateway (d.sig.Send)

	appsMu   sync.Mutex
	appUsers map[string]string // app connection -> tjena user (from the gateway)
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Println("wacall", version)
		return
	}
	var cfg Config
	if err := json.NewDecoder(os.Stdin).Decode(&cfg); err != nil {
		fmt.Fprintln(os.Stderr, "read config from stdin:", err)
		os.Exit(2)
	}
	lvl, err := zerolog.ParseLevel(cfg.LogLevel)
	if err != nil || cfg.LogLevel == "" {
		lvl = zerolog.InfoLevel
	}
	log := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, NoColor: true, TimeFormat: time.TimeOnly}).
		Level(lvl).With().Timestamp().Logger()
	if err = run(cfg, log); err != nil {
		log.Error().Err(err).Msg("wacall stopped")
		os.Exit(1)
	}
}

func run(cfg Config, log zerolog.Logger) error {
	if cfg.DataDir == "" || cfg.Listen == "" || cfg.APISecret == "" {
		return errors.New("config needs data_dir, listen and api_secret")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	d := &Daemon{cfg: cfg, log: log, appUsers: map[string]string{}}
	d.owners = newOwners(cfg.Owner, cfg.BridgeDB, log)
	d.mgr = newManager(log)
	d.mgr.owners = d.owners
	wa, err := openWA(ctx, filepath.Join(cfg.DataDir, "wacall.db"), log, d.mgr.Incoming, d.pushStatus)
	if err != nil {
		return err
	}
	d.wa = wa
	d.mgr.wa = wa
	defer wa.Close()

	if cfg.Gateway != "" && cfg.Token != "" {
		sig := newSignal(cfg.Gateway, cfg.Token, log, d.onMessage)
		d.out = sig.Send
		d.mgr.send = d.send
		d.sig = sig // last: pushStatus may run from now on
		go sig.Run(ctx)
	} else {
		d.mgr.send = func(Msg) {}
		log.Warn().Msg("no gateway configured; calls from the app are not possible")
	}

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: d.api(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	log.Info().Str("version", version).Str("listen", cfg.Listen).Msg("wacall running")

	<-ctx.Done()
	d.mgr.HangupAll()
	sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(sctx)
	return nil
}

// send: to the apps. A message for one app also names that app's user, so
// the gateway can't deliver it to anyone else.
func (d *Daemon) send(m Msg) {
	if m.To != "" && m.ToUser == "" {
		d.appsMu.Lock()
		m.ToUser = d.appUsers[m.To]
		d.appsMu.Unlock()
	}
	d.out(m)
}

// statusFor: the calls status one user may see (their accounts and calls).
func (d *Daemon) statusFor(user string) (WAStatus, []RingInfo) {
	st := d.wa.Status()
	st.Pairing = nil // pairing codes stay on the phone
	return d.owners.filterStatus(user, st), d.mgr.Ringing(user)
}

// callAccount: the WhatsApp account a user calls from. A member may only
// use their own; without a choice, their only one.
func (d *Daemon) callAccount(user, acct string, linked func() []string) (string, error) {
	if d.owners.IsAdmin(user) {
		return acct, nil // the admin may use any; WA.Account picks the only one
	}
	if acct != "" {
		if !d.owners.MayUse(user, acct) {
			return "", errors.New("That WhatsApp account isn't yours on this bridge.")
		}
		return acct, nil
	}
	mine := d.owners.Usable(user, linked())
	switch len(mine) {
	case 0:
		return "", errors.New("Calls are not set up for your WhatsApp account. Ask the bridge admin to link the calls device in the tjena Bridge app.")
	case 1:
		return mine[0], nil
	}
	return "", errors.New("Which WhatsApp account? (you have several)")
}

// onMessage handles a message from an app.
func (d *Daemon) onMessage(m Msg) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if m.From != "" {
		d.appsMu.Lock()
		if m.Type == "app_gone" {
			defer func() { d.appsMu.Lock(); delete(d.appUsers, m.From); d.appsMu.Unlock() }()
		} else {
			d.appUsers[m.From] = m.User
		}
		d.appsMu.Unlock()
	}
	switch m.Type {
	case "hello", "status":
		st, ring := d.statusFor(m.User)
		d.send(Msg{Type: "status", To: m.From, ToUser: m.User, Status: &st, Calls: ring})
	case "call":
		acct, err := d.callAccount(m.User, m.Account, func() []string { return phones(d.wa.Status()) })
		if err != nil {
			d.mgr.fail(m.From, m.ID, err.Error())
			return
		}
		m.Account = acct
		d.mgr.Dial(ctx, m)
	case "answer":
		d.mgr.Answer(ctx, m)
	case "reject":
		d.mgr.Reject(m)
	case "hangup":
		d.mgr.Hangup(m)
	case "video":
		d.mgr.Video(m)
	case "video_accept":
		d.mgr.VideoAccept(m)
	case "app_gone":
		d.mgr.AppGone(m.From)
	case "phone":
		// gateway notice, ignore
	default:
		d.log.Debug().Str("type", m.Type).Msg("unknown message")
	}
}

// pushStatus tells connected apps when a calls device goes on/offline:
// every user gets the status of their own accounts.
func (d *Daemon) pushStatus() {
	if d.sig == nil || d.out == nil || d.wa == nil {
		return
	}
	d.owners.Refresh() // an account may just have been linked or removed
	users := map[string]bool{}
	for _, u := range d.owners.Users(phones(d.wa.Status())) {
		users[u] = true
	}
	d.appsMu.Lock()
	for _, u := range d.appUsers {
		if u != "" {
			users[u] = true
		}
	}
	d.appsMu.Unlock()
	if len(users) == 0 {
		users[""] = true // no owner configured: unaddressed, to the owner's apps
	}
	for u := range users {
		st, _ := d.statusFor(u)
		d.out(Msg{Type: "status", ToUser: u, Status: &st})
	}
}

// ---------------------------------------------------------------- local API

func (d *Daemon) api() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		active, ring := d.mgr.counts()
		gw := map[string]any{"configured": d.sig != nil}
		if d.sig != nil {
			ok, e := d.sig.Status()
			gw["connected"], gw["error"] = ok, e
		}
		st := d.wa.Status()
		for i := range st.Accounts { // the bridge app is the admin: all accounts, with their user
			st.Accounts[i].User = d.owners.UserOf(st.Accounts[i].Phone)
		}
		writeJSON(w, 200, map[string]any{
			"version": version, "whatsapp": st, "gateway": gw,
			"active_calls": active, "ringing": ring,
		})
	})
	mux.HandleFunc("POST /link", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Phone string `json:"phone"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
		ps, err := d.wa.Link(body.Phone)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, ps)
	})
	mux.HandleFunc("POST /link/cancel", func(w http.ResponseWriter, r *http.Request) {
		d.wa.CancelLink()
		writeJSON(w, 200, map[string]any{})
	})
	mux.HandleFunc("POST /unlink", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Phone string `json:"phone"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
		if digitsOnly(body.Phone) == "" {
			writeJSON(w, 400, map[string]string{"error": "phone is required"})
			return
		}
		if err := d.wa.Unlink(r.Context(), body.Phone); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+d.cfg.APISecret)) != 1 {
			writeJSON(w, 401, map[string]string{"error": "unauthorized"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
