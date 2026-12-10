package main

import (
	"context"
	"sync"
	"time"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/store"
	"github.com/rs/zerolog"
)

// WhatsApp refuses a WhatsApp Web version that is a few months old ("Client
// outdated (405)"), and the library's built-in version ages with every month
// we don't update it. So the calls daemon asks web.whatsapp.com for the
// current version at start, and again whenever WhatsApp says it's outdated
// (the main bridge does the same).

var (
	versionMu      sync.Mutex
	versionChecked time.Time
)

// versionRecheck: don't ask web.whatsapp.com more often than this.
const versionRecheck = 10 * time.Minute

// latestWAVersion is replaced in tests.
var latestWAVersion = func(ctx context.Context) (store.WAVersionContainer, error) {
	v, err := whatsmeow.GetLatestVersion(ctx, nil)
	if err != nil {
		return store.WAVersionContainer{}, err
	}
	return *v, nil
}

// refreshWAVersion fetches the current WhatsApp Web version and uses it from
// now on. Returns the version in use afterwards.
func refreshWAVersion(ctx context.Context, log zerolog.Logger) store.WAVersionContainer {
	versionMu.Lock()
	defer versionMu.Unlock()
	cur := store.GetWAVersion()
	if !versionChecked.IsZero() && time.Since(versionChecked) < versionRecheck {
		return cur
	}
	versionChecked = time.Now()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	v, err := latestWAVersion(ctx)
	if err != nil {
		log.Warn().Err(err).Str("using", cur.String()).Msg("couldn't get the current WhatsApp Web version")
		return cur
	}
	if v != cur && !v.IsZero() {
		store.SetWAVersion(v)
		log.Info().Str("version", v.String()).Str("was", cur.String()).Msg("using the current WhatsApp Web version")
		return v
	}
	return cur
}

// clientOutdated: WhatsApp refused our version for this account. Get the
// current one and reconnect; if there is no newer one, say so in the status.
func (w *WA) clientOutdated(a *account) {
	failed := store.GetWAVersion()
	if refreshWAVersion(context.Background(), w.log) == failed {
		w.mu.Lock()
		a.lastError = "WhatsApp says this calls version is outdated. Update tjena Bridge."
		w.mu.Unlock()
		w.changed()
		return
	}
	a.cli.Disconnect()
	if err := a.cli.Connect(); err != nil {
		w.mu.Lock()
		a.lastError = "connect: " + err.Error()
		w.mu.Unlock()
		w.changed()
	}
}
