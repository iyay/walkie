package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/launcher"
	"walkie/internal/phonestart"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// heldBack says whether the hooks send conversation id to its start, at a question and at the
// end of its turn. The two must agree.
func heldBack(t *testing.T, dir, id string) bool {
	t.Helper()
	asked := false
	if out := askGuard(t, dir, id); out != "" {
		decision, reason := askDecision(t, out)
		asked = decision == "deny" && reason == phonestart.NotJoinedReason
	}
	ended := guardReason(t, dir, `{"session_id":"`+id+`","hook_event_name":"Stop"}`) == phonestart.NotJoinedReason
	if asked != ended {
		t.Fatalf("question held back %v, end of the turn held back %v; want the same", asked, ended)
	}
	return asked
}

// An agent walkie opens to replace another one runs in a terminal nobody reads until its own
// start took the session. Until then the hooks hold it back, and never after.
func TestAReplacingAgentIsHeldBackUntilItHoldsTheSession(t *testing.T) {
	const savedPath = "/opt/agents/bin:/usr/bin:/bin"
	for _, tc := range []struct {
		name string
		// open sends the command and gives the state folder and what the agent was opened with.
		open func(t *testing.T) (string, *launchRecorder)
		// join runs the agent's own walkie start as conversation "fresh".
		join func(t *testing.T, dir string, rec *launchRecorder) int
	}{
		{
			name: "takeover",
			open: func(t *testing.T) (string, *launchRecorder) {
				r, rec, _ := takeoverLaunchRig(t)
				serveTest(t, r.s, r.s.dir)
				statedir.WriteFile(launcher.LoginPath(r.s.dir), savedPath+"\n")
				// The start looks for the Claude Code above it and asks Claude's own list, so both
				// come from the test and never from the machine it runs on.
				useClaudeList(t)
				at := time.Date(2026, 11, 3, 9, 30, 0, 0, time.UTC)
				useFakeProcs(t, map[int]fakeProc{
					os.Getpid(): {ppid: 101, command: "/tmp/walkie.test", start: lstart(at)},
					101:         {ppid: 1, command: "claude", start: lstart(at)},
				})
				// The old agent's process is gone, so nothing has to be stopped first.
				statedir.WriteFile(filepath.Join(statedir.SessionDir(r.s.dir, 1), "owner"), `{"pid":9700001,"start":1}`+"\n")
				r.say(t, r.chat, "/takeover claude tmux")
				return r.s.dir, rec
			},
			join: func(t *testing.T, dir string, rec *launchRecorder) int {
				code, _, _ := runTestCLI(t, dir, "start", "--takeover", rec.launched[0].Env["WALKIE_TAKEOVER"], "--harness", "Claude Code", "--harness-id", "fresh")
				return code
			},
		},
		{
			name: "new",
			open: func(t *testing.T) (string, *launchRecorder) {
				fr := newFallbackRig(t)
				serveTest(t, fr.s, fr.dir)
				statedir.WriteFile(launcher.LoginPath(fr.dir), savedPath+"\n")
				fr.send("/new")
				return fr.dir, fr.rec
			},
			join: func(t *testing.T, dir string, rec *launchRecorder) int {
				code, _ := startBound(t, dir, 101, rec.launched[0].Env["WALKIE_SESSION"])
				return code
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, rec := tc.open(t)
			if len(rec.launched) != 1 {
				t.Fatalf("launched %d agents, want one", len(rec.launched))
			}
			// The daemon's own PATH is too short to find a harness.
			if got := rec.launched[0].Env["PATH"]; got != savedPath {
				t.Fatalf("the agent was opened with PATH %q, want the saved one", got)
			}
			for name, value := range rec.launched[0].Env {
				t.Setenv(name, value)
			}
			if token := rec.launched[0].Env["WALKIE_LAUNCH"]; token != "" {
				t.Fatalf("WALKIE_LAUNCH = %q, want it empty: this agent is on no worker list", token)
			}
			if !heldBack(t, dir, "fresh") {
				t.Fatal("an agent that does not hold its session yet was not held back")
			}
			if code := tc.join(t, dir, rec); code != 0 {
				t.Fatalf("the agent's start: exit %d", code)
			}
			// A conversation the agent starts inside itself has the same variables and no session.
			for _, id := range []string{"fresh", "inner"} {
				if heldBack(t, dir, id) {
					t.Fatalf("conversation %s was held back after the agent took the session", id)
				}
			}
		})
	}
}

// A /new that cannot save its claim opens nothing, so no agent waits unseen, and the old one
// keeps the session.
func TestNewOpensNothingWhenItsClaimCannotBeSaved(t *testing.T) {
	fr := newFallbackRig(t)
	d := filepath.Join(fr.dir, "sessions", "1")
	before := statedir.SessionFile(d, "harness-pid")
	// A file where the claims folder goes makes every save fail.
	if err := os.WriteFile(filepath.Join(fr.dir, "takeover-claims"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fr.send("/new")
	if len(fr.rec.launched) != 0 || len(fr.killed) != 0 {
		t.Fatalf("launched %d agents and signalled %v, want neither", len(fr.rec.launched), fr.killed)
	}
	if got := statedir.SessionFile(d, "harness-pid"); got != before {
		t.Fatalf("harness-pid %q, want it unchanged %q", got, before)
	}
	if r := fr.replies(); len(r) != 1 || !strings.Contains(r[0], "cannot save the claim for the new agent") {
		t.Fatalf("replies %q, want one that names the claim", r)
	}
}

// A claim left by a refused /new would wait for an agent nobody opened.
func TestANewRefusedBeforeItsLaunchLeavesNoClaim(t *testing.T) {
	fr := newFallbackRig(t)
	// With no place on record, walkie does not know where to open the agent.
	place, err := terminals.PlacePathIn(fr.dir, fallbackWS)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(place); err != nil {
		t.Fatal(err)
	}
	fr.send("/new")
	if r := fr.replies(); len(r) != 1 || !strings.Contains(r[0], "has no tmux place on record") {
		t.Fatalf("replies %q, want one that names the missing place", r)
	}
	if claims, _ := filepath.Glob(filepath.Join(fr.dir, "takeover-claims", "*.json")); len(claims) != 0 {
		t.Fatalf("a refused /new left the claims %q", claims)
	}
}

// A new agent walkie cannot prove never gets the session, so its start goes on as usual and may
// have to ask the user. The hooks must let it.
func TestANewAgentWalkieCannotProveMayAsk(t *testing.T) {
	fr := newFallbackRig(t)
	u := &unprovedTmux{launchRecorder: fr.rec, res: terminals.LaunchResult{Container: "walkie-ab12", Terminal: "%7", State: terminals.LaunchStarted}}
	terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return u }
	fr.send("/new")
	if len(fr.rec.launched) != 1 || fr.rec.launched[0].Env["WALKIE_TAKEOVER"] == "" {
		t.Fatalf("launched %+v, want one agent with a claim", fr.rec.launched)
	}
	for name, value := range fr.rec.launched[0].Env {
		t.Setenv(name, value)
	}
	if heldBack(t, fr.dir, "fresh") {
		t.Fatal("an agent that cannot get the session is still held back")
	}
}
