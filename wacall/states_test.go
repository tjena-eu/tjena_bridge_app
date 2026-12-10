package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/rs/zerolog"
)

// A call's state never goes back: once "active", a late "accepted" or
// "connecting" must not reach the app (it then showed "Connecting…").
func TestStatesOnlyGoForward(t *testing.T) {
	m := newManager(zerolog.Nop())
	var got []string
	m.send = func(msg Msg) { got = append(got, msg.State) }
	s := &session{id: "c1", app: "app1"}
	for _, st := range []string{"calling", "ringing", "calling", "accepted", "connecting", "active", "accepted", "connecting", "active"} {
		m.setState(s, st, "")
	}
	want := []string{"calling", "ringing", "accepted", "active"}
	if len(got) != len(want) {
		t.Fatalf("sent %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sent %v, want %v", got, want)
		}
	}
}

// The answer doesn't wait for every candidate: host candidates are enough
// without any ICE server configured (gathering completes at once).
func TestGatherEnoughWithoutServers(t *testing.T) {
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio); err != nil {
		t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	done := gatherEnough(pc, false)
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), gatherMax)
	defer cancel()
	start := time.Now()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("gathering did not finish")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestCallLoggerKeepsOnlyRotationDebug(t *testing.T) {
	var buf bytes.Buffer
	log := callLogger(zerolog.New(&buf).Level(zerolog.InfoLevel))
	log.Debug().Int("orientation", 3).Uint8("media_frame_info", 0x2f).Msg("updated peer video orientation from RTP")
	log.Debug().Msg("peer requested a video keyframe")
	log.Info().Msg("call started")
	out := buf.String()
	if !strings.Contains(out, "media_frame_info") || strings.Contains(out, "keyframe") || !strings.Contains(out, "call started") {
		t.Fatalf("log: %s", out)
	}
}
