package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"walkie/internal/wire"

	"walkie/internal/daemonapi"
	"walkie/internal/ownership"
	"walkie/internal/peers"
	"walkie/internal/statedir"
)

// The sender of a peer request is the session whose recorded harness process is the caller or
// one of its first ancestors, read from the socket itself. A name in the request proves nothing.
func TestPeerSenderFromSocketCredentials(t *testing.T) {
	at := time.Date(2026, 10, 29, 8, 33, 26, 0, time.UTC)
	self := os.Getpid()
	const harness = 9100001
	rig := func(t *testing.T, procs map[int]fakeProc, owner ownership.Record) (*cli, string) {
		t.Helper()
		s, dir, _ := peerRig(t)
		serveTest(t, s, dir)
		useFakeProcs(t, procs)
		if owner.Pid != 0 {
			data, _ := json.Marshal(owner)
			statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness-pid"), string(data)+"\n")
		}
		return newCLI(dir), dir
	}
	// The test process runs under a shell under the harness, like a real walkie call.
	chain := map[int]fakeProc{
		self:    {ppid: 9100000, command: "/tmp/walkie.test", start: lstart(at)},
		9100000: {ppid: harness, command: "/bin/zsh -c walkie peer", start: lstart(at)},
		harness: {ppid: 1, command: "claude", start: lstart(at)},
	}
	send := func(c *cli, from string) daemonapi.Response {
		parts := map[string]string{}
		if from != "" {
			parts["from"] = from
		}
		r, _ := c.Ask(wire.Request{Cmd: "peersend", To: "2", Text: "please review", Parts: parts})
		return r
	}

	t.Run("the recorded harness above the caller sends", func(t *testing.T) {
		c, dir := rig(t, chain, ownership.Record{Pid: harness, Start: at.Unix()})
		for _, from := range []string{"1", ""} {
			if r := send(c, from); !r.OK {
				t.Fatalf("from %q refused: %+v", from, r)
			}
		}
		for _, item := range peerQueue(t, dir, 2) {
			if item.PeerSource != 1 {
				t.Fatalf("queued sender %d, want 1", item.PeerSource)
			}
		}
	})

	t.Run("adversarial callers are refused", func(t *testing.T) {
		for name, tc := range map[string]struct {
			procs map[int]fakeProc
			owner ownership.Record
			from  string
		}{
			"forged from":           {chain, ownership.Record{Pid: harness, Start: at.Unix()}, "3"},
			"only a workspace file": {chain, ownership.Record{}, "1"},
			"reused pid":            {chain, ownership.Record{Pid: harness, Start: at.Unix() - 60}, "1"},
			"no matching ancestor":  {map[int]fakeProc{self: {ppid: 1, command: "/tmp/walkie.test", start: lstart(at)}}, ownership.Record{Pid: harness, Start: at.Unix()}, "1"},
		} {
			t.Run(name, func(t *testing.T) {
				c, dir := rig(t, tc.procs, tc.owner)
				if r := send(c, tc.from); r.OK {
					t.Fatalf("accepted: %+v", r)
				}
				if q := peerQueue(t, dir, 2); len(q) != 0 {
					t.Fatalf("queued %+v", q)
				}
			})
		}
	})

	t.Run("an ancestor past the limit does not count", func(t *testing.T) {
		procs := map[int]fakeProc{}
		pid := self
		for i := 0; i <= peers.PeerAncestorLimit; i++ {
			next := 9200000 + i
			procs[pid] = fakeProc{ppid: next, command: "/bin/zsh", start: lstart(at)}
			pid = next
		}
		procs[pid] = fakeProc{ppid: 1, command: "claude", start: lstart(at)}
		c, _ := rig(t, procs, ownership.Record{Pid: pid, Start: at.Unix()})
		if r := send(c, "1"); r.OK {
			t.Fatalf("a harness %s steps up was accepted", strconv.Itoa(peers.PeerAncestorLimit+1))
		}
	})
}
