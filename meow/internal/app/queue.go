package app

import (
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/wire"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/queue"
	"walkie/internal/statedir"
)

// serveQueue answers wait and peek on one connection. wait blocks until the session has items;
// peek answers at once. Either way the client then sends {"cmd":"ack"} to drop what it got,
// or {"cmd":"release"} to give it back and hear when that is done; a connection that ends
// with neither gives the items back too.
func (s *server) serveQueue(conn net.Conn, dec *json.Decoder, r wire.Request) {
	enc := json.NewEncoder(conn)
	if !statedir.SessionNumber.MatchString(r.To) {
		enc.Encode(daemonapi.Fail("not a session number"))
		return
	}
	n, _ := strconv.Atoi(r.To)
	q := s.q
	q.Mu.Lock()
	q.NextID++
	id := q.NextID
	if r.Cmd == "wait" {
		if q.Waiting[n] {
			q.Mu.Unlock()
			enc.Encode(daemonapi.Fail("session " + r.To + " " + daemonapi.WaitOpenText))
			return
		}
		q.Waiting[n] = true
		q.LastWait[n] = platform.LeaseNow()
	}
	q.Mu.Unlock()
	// end gives back the items this connection still holds and frees the wait slot. It runs
	// once: before an ack or release answer, or on every other way out. q.Waiting does not say which wait
	// owns the slot, so a second run could free the slot of a newer wait. Only a wait frees
	// the slot, since a peek never took it.
	ended := false
	end := func() {
		if ended {
			return
		}
		ended = true
		if s.beforeRelease != nil {
			s.beforeRelease()
		}
		s.q.Release(n, id)
		if r.Cmd == "wait" {
			q.Mu.Lock()
			delete(q.Waiting, n)
			q.Mu.Unlock()
		}
	}
	defer end()

	clienv.TouchSessionSeen(s.dir, n)
	every := s.keepalive
	if every <= 0 {
		every = queue.KeepaliveEvery
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	// The client's next request arrives in its own goroutine: a client that leaves without
	// the ack must free this wait at once, not at the next keepalive, or the next watcher of
	// the session is refused while nobody is listening.
	nextReq := make(chan wire.Request, 1)
	gone := make(chan error, 1)
	go func() {
		var a wire.Request
		if err := dec.Decode(&a); err != nil {
			gone <- err
			return
		}
		nextReq <- a
	}()
	var items []delivery.Routed
	for {
		var wake <-chan struct{}
		items, wake = s.q.Take(s.dir, n, id)
		if len(items) > 0 || r.Cmd == "peek" {
			break
		}
		select {
		case <-wake:
		case <-gone:
			return
		case <-tick.C:
			if enc.Encode(daemonapi.Response{OK: true, Keepalive: true}) != nil {
				return
			}
			clienv.TouchSessionSeen(s.dir, n)
		}
	}
	if len(items) > 0 {
		clienv.TouchSessionSeen(s.dir, n)
	}
	if enc.Encode(daemonapi.Response{OK: true, Items: items}) != nil || len(items) == 0 {
		return
	}
	var a wire.Request
	select {
	case a = <-nextReq:
	case <-gone:
		return
	}
	if a.Cmd == "release" {
		// The watcher waits for this answer, so the replies must be back in the queue first.
		end()
		enc.Encode(daemonapi.Response{OK: true})
		return
	}
	if a.Cmd != "ack" {
		return
	}
	// Parts["keep"] is the quiet items to leave in the queue, joined with commas.
	err := s.q.Ack(s.dir, n, id, strings.Split(a.Parts["keep"], ",")...)
	// A watcher opens its next wait as soon as it reads this answer, so the slot is free first.
	end()
	if err != nil {
		enc.Encode(daemonapi.Fail("ack: " + err.Error()))
	} else {
		// The orders are recorded when the watcher says "delivered", not here: it acks one
		// agent round trip late, and the 💭 must not wait for that.
		enc.Encode(daemonapi.Response{OK: true})
	}
	if s.afterAck != nil {
		s.afterAck()
	}
}
