package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/phonestart"
	"walkie/internal/statedir"
	"walkie/internal/watching"
	"walkie/internal/wire"
)

// turnEnds is a fake daemon on dir's socket. It answers every request and keeps each turnend
// request it got.
type turnEnds struct {
	mu   sync.Mutex
	reqs []wire.Request
}

func listenTurnEnds(t *testing.T, dir string) *turnEnds {
	t.Helper()
	te := &turnEnds{}
	ln := listenUnix(t, filepath.Join(dir, "meow.sock"))
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var r wire.Request
				if json.NewDecoder(conn).Decode(&r) != nil {
					return
				}
				if r.Cmd == "turnend" {
					te.mu.Lock()
					te.reqs = append(te.reqs, r)
					te.mu.Unlock()
				}
				json.NewEncoder(conn).Encode(daemonapi.Response{OK: true})
			}()
		}
	}()
	return te
}

func (te *turnEnds) got() []wire.Request {
	te.mu.Lock()
	defer te.mu.Unlock()
	return append([]wire.Request(nil), te.reqs...)
}

// Every stop the guard lets through for the session's own turn tells the daemon the turn
// ended, once. A stop it blocks sends the agent back, so the turn goes on and nothing is sent.
func TestStopTellsTheTurnEnd(t *testing.T) {
	lease := func(c *cli) { watching.WriteLease(&c.Env, 1) }
	order := func(c *cli) {
		lease(c)
		writeOpenEntries(t, c, 1, []openEntry{{longOrder, delivery.AdmissionConfirmed}})
	}
	for _, tc := range []struct {
		name    string
		payload string
		setup   func(c *cli)
		ends    bool
	}{
		{"let through", `{"session_id":"c-1"}`, lease, true},
		{"hook active", `{"session_id":"c-1","stop_hook_active":true}`, nil, true},
		{"off WhatsApp", `{"session_id":"c-1"}`, func(c *cli) { statedir.WriteFile(filepath.Join(c.SessionDir(1), "idle"), "") }, true},
		{"background", `{"session_id":"c-1","stop_hook_active":true}`, order, true},
		{"no watcher", `{"session_id":"c-1"}`, nil, false},
		{"open order", `{"session_id":"c-1"}`, order, false},
		{"unbound", `{"session_id":"c-other"}`, lease, false},
		{"pre tool", `{"session_id":"c-1","hook_event_name":"PreToolUse"}`, lease, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, dir := guardFixture(t, 1, "c-1")
			te := listenTurnEnds(t, dir)
			if tc.setup != nil {
				tc.setup(c)
			}
			if code, _ := runWatchGuard(t, dir, tc.payload); code != 0 {
				t.Fatalf("exit %d", code)
			}
			got := te.got()
			if !tc.ends {
				if len(got) != 0 {
					t.Fatalf("turn ends %+v, want none", got)
				}
				return
			}
			if len(got) != 1 || got[0].To != "1" || got[0].Parts["session"] != "c-1" {
				t.Fatalf("turn ends %+v, want one for session 1 and c-1", got)
			}
		})
	}
}

// A stop from a Claude Code that is not the session's agent is not the session's turn.
func TestStopFromAnotherAgentTellsNoTurnEnd(t *testing.T) {
	t.Run("another conversation", func(t *testing.T) {
		c, dir := claudeGuardRig(t, "other-conv")
		te := listenTurnEnds(t, dir)
		// With a watcher and nothing open, only the conversation check stops the turn end.
		watching.WriteLease(&c.Env, 1)
		runWatchGuard(t, dir, `{"session_id":"claude-1","hook_event_name":"Stop"}`)
		if got := te.got(); len(got) != 0 {
			t.Fatalf("turn ends %+v, want none", got)
		}
	})
	t.Run("another process", func(t *testing.T) {
		c, dir := guardFixture(t, 1, "c-1")
		te := listenTurnEnds(t, dir)
		d := c.SessionDir(1)
		statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
		statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":9700001,"start":`+strconv.FormatInt(boardAt.Unix(), 10)+"}\n")
		useFakeProcs(t, map[int]fakeProc{
			os.Getpid(): {ppid: 9600002, command: "/tmp/walkie.test", start: lstart(boardAt)},
			9600002:     {ppid: 1, command: "claude", start: lstart(boardAt)},
			9700001:     {ppid: 1, command: "claude", start: lstart(boardAt)},
		})
		useClaudeList(t)
		claimClock(t, nil)
		watching.WriteLease(&c.Env, 1)
		runWatchGuard(t, dir, `{"session_id":"c-1","hook_event_name":"Stop"}`)
		if got := te.got(); len(got) != 0 {
			t.Fatalf("turn ends %+v, want none", got)
		}
	})
}

// With the daemon down the stop still goes through at once.
func TestStopWithTheDaemonDownStillEnds(t *testing.T) {
	c, dir := guardFixture(t, 1, "c-1")
	watching.WriteLease(&c.Env, 1)
	start := time.Now()
	if code, out := runWatchGuard(t, dir, `{"session_id":"c-1"}`); code != 0 || out != "" {
		t.Fatalf("exit %d, printed %q", code, out)
	}
	if waited := time.Since(start); waited > 2*time.Second {
		t.Fatalf("the hook waited %s", waited)
	}
}

// An agent walkie opened that has not joined its group ends its turn with a question nobody
// reads, so its stop is held once and it is sent to its start. A conversation that holds a
// session keeps its own block, whatever the launch variables say.
func TestWatchGuardHoldsTheTurnOfAnAgentThatHasNotJoined(t *testing.T) {
	for _, tc := range []struct{ name, payload, want string }{ // want is how the reason starts
		{"a stop", `{"session_id":"new-1","hook_event_name":"Stop"}`, phonestart.NotJoinedReason},
		{"a stop after the block", `{"session_id":"new-1","hook_event_name":"Stop","stop_hook_active":true}`, ""},
		{"a tool call", `{"session_id":"new-1","hook_event_name":"PreToolUse"}`, ""},
		{"a conversation that holds a session", `{"session_id":"c-1","hook_event_name":"Stop"}`, "WhatsApp session #1 has no watcher running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, dir := guardFixture(t, 1, "c-1")
			launchedNotJoined(t, dir)
			if got := guardReason(t, dir, tc.payload); !strings.HasPrefix(got, tc.want) || (tc.want == "" && got != "") {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}
