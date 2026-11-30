package main

import (
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
)

// Gathering every ICE candidate can take many seconds (an unreachable TURN
// address or network waits for its timeout), and the answer goes out only
// afterwards. A relay candidate always works, so stop shortly after the
// first one; without TURN, after the first server-reflexive one.
const (
	gatherAfterGood = 250 * time.Millisecond
	gatherMax       = 3 * time.Second
)

// gatherEnough returns a channel that closes once gathering is complete or
// a candidate that will connect is there. Call before SetLocalDescription.
func gatherEnough(pc *webrtc.PeerConnection, haveTURN bool) <-chan struct{} {
	done := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(done) }) }
	good := webrtc.ICECandidateTypeSrflx
	if haveTURN {
		good = webrtc.ICECandidateTypeRelay
	}
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		switch {
		case c == nil: // gathering complete
			finish()
		case c.Typ == good:
			time.AfterFunc(gatherAfterGood, finish)
		}
	})
	return done
}
