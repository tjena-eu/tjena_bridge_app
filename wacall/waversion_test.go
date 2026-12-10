package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/polymorfa/hypermeow/store"
	"github.com/rs/zerolog"
)

func TestRefreshWAVersion(t *testing.T) {
	orig, fetch := store.GetWAVersion(), latestWAVersion
	t.Cleanup(func() {
		store.SetWAVersion(orig)
		latestWAVersion = fetch
		versionChecked = time.Time{}
	})
	newer := store.WAVersionContainer{2, 3000, orig[2] + 1000}
	calls := 0
	latestWAVersion = func(context.Context) (store.WAVersionContainer, error) {
		calls++
		return newer, nil
	}
	versionChecked = time.Time{}
	if got := refreshWAVersion(context.Background(), zerolog.Nop()); got != newer || store.GetWAVersion() != newer {
		t.Fatalf("got %v, in use %v, want %v", got, store.GetWAVersion(), newer)
	}
	// Asked again right away: no new request, same version.
	refreshWAVersion(context.Background(), zerolog.Nop())
	if calls != 1 {
		t.Fatalf("fetched %d times, want 1", calls)
	}
	// Fetch fails: keep the version in use.
	versionChecked = time.Time{}
	latestWAVersion = func(context.Context) (store.WAVersionContainer, error) {
		return store.WAVersionContainer{}, errors.New("offline")
	}
	if got := refreshWAVersion(context.Background(), zerolog.Nop()); got != newer {
		t.Fatalf("after failed fetch got %v, want %v", got, newer)
	}
}
