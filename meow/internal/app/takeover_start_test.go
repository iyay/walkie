package app

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/lifecycle"

	"walkie/internal/daemonapi"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/wsops"
)

// tkStartRig is session 1 of one harness whose owner stopped, plus a fake daemon answer to the
// request that stops a live owner.
type tkStartRig struct {
	*harnessRig
	// stops is every session the start asked the daemon to stop, in order.
	stops []int
	// stopTokens is the claim token each stop ask carried.
	stopTokens []string
	// dones is every session and token the start told the daemon it finished.
	dones []string
	// asked is the effort each finished start gave the daemon, as the user asked for it.
	asked []string
	// noCaller leaves this process without a harness of its own, so the caller cannot be found.
	noCaller bool
}

func newTakeoverStartRig(t *testing.T, harness string, answer func(r *tkStartRig) (daemonapi.Response, string)) *tkStartRig {
	t.Helper()
	r := &tkStartRig{harnessRig: newHarnessRig(t, harness)}
	old := lifecycle.AskTakeoverStop
	lifecycle.AskTakeoverStop = func(_ *clienv.Env, n int, token string) (daemonapi.Response, string) {
		r.stops = append(r.stops, n)
		r.stopTokens = append(r.stopTokens, token)
		if answer == nil {
			return daemonapi.Response{OK: true}, ""
		}
		return answer(r)
	}
	oldDone := lifecycle.TellTakeoverDone
	lifecycle.TellTakeoverDone = func(_ *clienv.Env, n int, token, asked string) (daemonapi.Response, string) {
		r.dones = append(r.dones, fmt.Sprintf("%d %s", n, token))
		r.asked = append(r.asked, asked)
		return daemonapi.Response{OK: true}, ""
	}
	t.Cleanup(func() { lifecycle.AskTakeoverStop, lifecycle.TellTakeoverDone = old, oldDone })
	return r
}

// claim saves a good claim for session 1 and gives its token.
func (r *tkStartRig) claim(t *testing.T, change func(*wsops.TakeoverClaim)) string {
	t.Helper()
	c := wsops.TakeoverClaim{Token: tkToken, Session: 1, HarnessID: "old-id", Harness: "Claude Code", Terminal: "tmux", MadeAt: time.Now()}
	if change != nil {
		change(&c)
	}
	if err := wsops.SaveTakeoverClaim(r.dir, c); err != nil {
		t.Fatal(err)
	}
	return c.Token
}

// startAs runs walkie start --takeover as a new session of the given harness.
func (r *tkStartRig) startAs(t *testing.T, harness, token string) (int, string, string) {
	t.Helper()
	if harness != r.harness && !r.noCaller {
		r.runUnder(harness, newOwnerPid)
	}
	return runTestCLI(t, r.dir, "start", "--takeover", token, "--harness", harness, "--harness-id", "new-id")
}

// effortConversation is a conversation id in the shape Claude Code gives, which walkie needs
// before it reads the record of one.
const effortConversation = "a1b2c3d4-aaaa-4bbb-8ccc-dddddddddddd"

// claudeRuns makes Claude Code's own record say the conversation runs this effort. It uses a
// home of its own, so no test reads the real one.
func claudeRuns(t *testing.T, id, effort string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := filepath.Join(home, ".claude", "projects", "-work-app")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"assistant","effort":"` + effort + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(project, id+".jsonl"), []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
}

// codexRuns makes the Codex record in this Codex home say the conversation runs this effort.
func codexRuns(t *testing.T, home, id, effort string) {
	t.Helper()
	day := filepath.Join(home, "sessions", "2026", "12", "23")
	if err := os.MkdirAll(day, 0700); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"turn_context","payload":{"effort":"` + effort + `"}}` + "\n"
	if err := os.WriteFile(filepath.Join(day, "rollout-2026-12-23T04-00-00-"+id+".jsonl"), []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
}

// numberFirst fails unless a finished takeover printed the bare session number as its first
// line, and the moved line once after it. walkie up reads only that first line.
func numberFirst(t *testing.T, out string) {
	t.Helper()
	first, rest, _ := strings.Cut(out, "\n")
	if first != "1" || strings.Count(rest, "moved from") != 1 {
		t.Fatalf("out %q, want the number 1 first and the moved line once after it", out)
	}
}

func (r *tkStartRig) said(line string) int {
	r.wa.mu.Lock()
	defer r.wa.mu.Unlock()
	count := 0
	for _, s := range r.wa.sent {
		if s == "text "+strings.TrimSpace(readSessionFileQuiet(r.dir, 1, "group"))+" "+line {
			count++
		}
	}
	return count
}

func (r *tkStartRig) photos() int {
	r.wa.mu.Lock()
	defer r.wa.mu.Unlock()
	return len(r.wa.photos)
}

func (r *tkStartRig) sessionFolders(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(r.dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	return names
}

// bindingFiles is what ties session 1 to its owner. A refused takeover leaves all of it alone.
func (r *tkStartRig) bindingFiles() map[string]string {
	files := map[string]string{}
	for _, name := range []string{"harness", "harness-id", "owner", "codex-home", "harness-pid", "model", "stop"} {
		files[name] = statedir.SessionFile(filepath.Join(r.dir, "sessions", "1"), name)
	}
	return files
}

func TestStartTakeover(t *testing.T) {
	// The old owner is dead: no stop is asked, and the session moves.
	t.Run("a dead owner's session moves to another harness with no stop", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", nil)
		token := r.claim(t, func(c *wsops.TakeoverClaim) { c.Model = "Opus 5.5" })
		folders, madeNames, photos := r.sessionFolders(t), len(r.wa.madeNames), r.photos()
		code, out, errOut := r.startAs(t, "Claude Code", token)
		if code != 0 {
			t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
		}
		numberFirst(t, out)
		if len(r.stops) != 0 {
			t.Fatalf("a dead owner was asked to stop: %v", r.stops)
		}
		d := filepath.Join(r.dir, "sessions", "1")
		if got := strings.TrimSpace(statedir.SessionFile(d, "harness")); got != "Claude Code" {
			t.Fatalf("harness %q, want Claude Code", got)
		}
		if got := r.owner(t); got != "new-id" {
			t.Fatalf("harness-id %q, want new-id", got)
		}
		if got := strings.TrimSpace(statedir.SessionFile(d, "model")); got != "Opus 5.5" {
			t.Fatalf("model %q, want the claim's model", got)
		}
		if _, err := os.Stat(filepath.Join(d, "stop")); err == nil {
			t.Fatal("the moved session is still paused")
		}
		if got := r.sessionFolders(t); !slices.Equal(got, folders) || len(r.wa.madeNames) != madeNames {
			t.Fatalf("a takeover made a session or group: folders %v then %v, groups %d then %d", folders, got, madeNames, len(r.wa.madeNames))
		}
		if !strings.Contains(out, "moved from") || r.said("Session #1 moved from OMP to Claude Code.") != 1 {
			t.Fatalf("the move is not told once (out %q, sent %q)", out, r.wa.sent)
		}
		if icon, _ := harnessrt.HarnessIcon("Claude Code", strings.TrimSpace(statedir.SessionFile(d, "group")), 1); r.photos() != photos+1 || !bytes.Equal(r.wa.photos[len(r.wa.photos)-1], icon) {
			t.Fatal("the group did not get the Claude Code icon")
		}
	})

	// The daemon's clock for the takeover stops only when the start says it finished.
	t.Run("a finished takeover tells the daemon once, a refused one never", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", nil)
		token := r.claim(t, nil)
		if code, out, errOut := r.startAs(t, "Claude Code", token); code != 0 {
			t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
		}
		if want := "1 " + token; len(r.dones) != 1 || r.dones[0] != want {
			t.Fatalf("dones %q, want [%q]", r.dones, want)
		}
		r2 := newTakeoverStartRig(t, "OMP", nil)
		used := r2.claim(t, nil)
		r2.startAs(t, "Claude Code", used)
		r2.dones = nil
		r2.startAs(t, "Claude Code", used)
		if len(r2.dones) != 0 {
			t.Fatalf("a refused start told the daemon it finished: %q", r2.dones)
		}
	})

	t.Run("a dead owner's session restarts in the same harness and the group hears it", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", nil)
		token := r.claim(t, nil)
		photos := r.photos()
		code, out, errOut := r.startAs(t, "OMP", token)
		if code != 0 {
			t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
		}
		numberFirst(t, out)
		if got := r.owner(t); got != "new-id" {
			t.Fatalf("harness-id %q, want new-id", got)
		}
		if got := strings.TrimSpace(readSessionFile(t, r.dir, 1, "model")); got != "unknown" {
			t.Fatalf("model %q, want unknown when the claim has none", got)
		}
		if r.said("Session #1 restarted in OMP.") != 1 {
			t.Fatalf("the restart is not told once: sent %q", r.wa.sent)
		}
		if r.photos() != photos {
			t.Fatal("a same-harness restart changed the group icon")
		}
	})

	// An idle agent the idle stop paused keeps a waiting watcher. It is still an idle owner, and
	// its watcher ends with it, so the claimed takeover goes on.
	t.Run("a live owner whose paused watcher waits is stopped and moved", func(t *testing.T) {
		var waiter *os.File
		r := newTakeoverStartRig(t, "OMP", func(r *tkStartRig) (daemonapi.Response, string) {
			delete(r.procs, oldOwnerPid)
			waiter.Close()
			return daemonapi.Response{OK: true}, ""
		})
		r.oldOwnerLive()
		os.WriteFile(filepath.Join(r.dir, "sessions", "1", "stop"), nil, 0600)
		f, err := os.OpenFile(filepath.Join(r.dir, "sessions", "1", "pause.lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		waiter = f
		t.Cleanup(func() { f.Close() })
		token := r.claim(t, nil)
		code, out, errOut := r.startAs(t, "Claude Code", token)
		if code != 0 {
			t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
		}
		if !slices.Equal(r.stops, []int{1}) {
			t.Fatalf("stops asked %v, want [1]", r.stops)
		}
		if got := strings.TrimSpace(readSessionFile(t, r.dir, 1, "harness")); got != "Claude Code" {
			t.Fatalf("harness %q, want Claude Code", got)
		}
	})

	// The daemon stops an agent only for the running takeover's own claim.
	t.Run("the stop ask carries the start's own claim token", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", func(r *tkStartRig) (daemonapi.Response, string) {
			delete(r.procs, oldOwnerPid)
			return daemonapi.Response{OK: true}, ""
		})
		r.oldOwnerLive()
		token := r.claim(t, nil)
		if code, out, errOut := r.startAs(t, "Claude Code", token); code != 0 {
			t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
		}
		if !slices.Equal(r.stopTokens, []string{token}) {
			t.Fatalf("stop tokens %q, want [%q]", r.stopTokens, token)
		}
	})

	t.Run("a live idle owner is asked to stop, then the session moves", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", func(r *tkStartRig) (daemonapi.Response, string) {
			delete(r.procs, oldOwnerPid)
			return daemonapi.Response{OK: true}, ""
		})
		r.oldOwnerLive()
		token := r.claim(t, nil)
		code, out, errOut := r.startAs(t, "Claude Code", token)
		if code != 0 {
			t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
		}
		numberFirst(t, out)
		if !slices.Equal(r.stops, []int{1}) {
			t.Fatalf("stops asked %v, want [1]", r.stops)
		}
		if got := r.owner(t); got != "new-id" {
			t.Fatalf("harness-id %q, want new-id", got)
		}
	})

	// The notice shows the saved model, so its effort must be the one the harness runs. What the
	// agent wrote and what the user asked for are no proof of it.
	for _, tc := range []struct {
		name, flag, claimModel, claimEffort, runs, want string
	}{
		{"the harness's effort wins over the agent's and the claim's", "Opus 5.5 · low", "opus", "high", "xhigh", "Opus 5.5 · xhigh"},
		{"the claim's model stands in for a missing report", "", "opus", "high", "xhigh", "opus · xhigh"},
		{"an effort nobody can read is left out", "Opus 5.5 · low", "opus", "high", "", "Opus 5.5"},
		{"a claim's effort is never saved", "", "opus", "high", "", "opus"},
		{"a claim with an effort only saves unknown", "", "", "medium", "", "unknown"},
		{"nothing known saves unknown", "", "", "", "", "unknown"},
	} {
		t.Run("the saved model: "+tc.name, func(t *testing.T) {
			r := newTakeoverStartRig(t, "OMP", nil)
			token := r.claim(t, func(c *wsops.TakeoverClaim) { c.Model, c.Effort = tc.claimModel, tc.claimEffort })
			r.runUnder("Claude Code", newOwnerPid)
			claudeRuns(t, effortConversation, tc.runs)
			args := []string{"start", "--takeover", token, "--harness", "Claude Code", "--harness-id", effortConversation}
			if tc.flag != "" {
				args = append(args, "--model", tc.flag)
			}
			code, out, errOut := runTestCLI(t, r.dir, args...)
			if code != 0 {
				t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
			}
			if got := strings.TrimSpace(readSessionFile(t, r.dir, 1, "model")); got != tc.want {
				t.Fatalf("model %q, want %q", got, tc.want)
			}
			if !slices.Equal(r.asked, []string{tc.claimEffort}) {
				t.Fatalf("the daemon heard the asked effort %q, want [%q]", r.asked, tc.claimEffort)
			}
		})
	}

	// walkie up runs the same start and reads its first line as the number.
	t.Run("walkie up with a claim binds the session and finds its number", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", nil)
		token := r.claim(t, nil)
		r.runUnder("Claude Code", newOwnerPid)
		code, out, errOut := runTestCLI(t, r.dir, "up", "--no-watch", "--takeover", token, "--harness", "Claude Code", "--harness-id", "new-id")
		if code != 0 || !strings.HasPrefix(out, "session #1: ") || strings.Contains(errOut, "no session number") {
			t.Fatalf("up: exit %d (out %q err %q), want session #1 named first", code, out, errOut)
		}
		if got := r.owner(t); got != "new-id" {
			t.Fatalf("harness-id %q, want new-id", got)
		}
	})

	// Every path that does not move the session leaves all of its binding as it was.
	refused := func(t *testing.T, r *tkStartRig, token, harness string, wantStops int, why string) {
		t.Helper()
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "handoff.md"), "a handoff\n")
		before, sent, photos := r.bindingFiles(), len(r.wa.sent), r.photos()
		code, out, errOut := r.startAs(t, harness, token)
		if strings.Contains(out, "handoff.md") {
			t.Fatalf("a refused takeover named a context file: %q", out)
		}
		if code != 1 || !strings.Contains(errOut, why) {
			t.Fatalf("exit %d (out %q err %q), want a refusal saying %q", code, out, errOut, why)
		}
		if slices.Contains(strings.Split(out, "\n"), "1") {
			t.Fatalf("a refused takeover printed a session number: %q", out)
		}
		if len(r.stops) != wantStops {
			t.Fatalf("stops asked %v, want %d", r.stops, wantStops)
		}
		if after := r.bindingFiles(); !mapsEqual(after, before) {
			t.Fatalf("a refused takeover changed the session:\nbefore %v\nafter  %v", before, after)
		}
		if len(r.wa.sent) != sent || r.photos() != photos {
			t.Fatalf("a refused takeover told the group: %q", r.wa.sent[sent:])
		}
	}

	t.Run("a stop the daemon refuses leaves the session with its owner", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", func(*tkStartRig) (daemonapi.Response, string) {
			return daemonapi.Response{Error: "the old agent is busy"}, "the old agent is busy"
		})
		r.oldOwnerLive()
		refused(t, r, r.claim(t, nil), "Claude Code", 1, "the old agent is busy")
	})

	t.Run("a stop that leaves the owner alive keeps the session as it was", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", nil)
		r.oldOwnerLive()
		refused(t, r, r.claim(t, nil), "Claude Code", 1, "still alive")
	})

	t.Run("an owner nobody can check keeps its session and is not stopped", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", nil)
		os.Remove(filepath.Join(r.dir, "sessions", "1", "owner"))
		refused(t, r, r.claim(t, nil), "Claude Code", 0, "cannot tell whether the old agent lives")
	})

	// The refusal comes before the stop, so the live old agent keeps running its session.
	t.Run("an id another session holds is never taken and the live owner is not stopped", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", nil)
		r.oldOwnerLive()
		one, two := filepath.Join(r.dir, "sessions", "1"), filepath.Join(r.dir, "sessions", "2")
		if err := os.MkdirAll(two, 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(two, "harness-id"), "new-id\n")
		// refused writes this same handoff file, so the snapshot holds it already.
		statedir.WriteFile(filepath.Join(one, "handoff.md"), "a handoff\n")
		wasOne, wasTwo := sessionFiles(t, one), sessionFiles(t, two)
		refused(t, r, r.claim(t, nil), "Claude Code", 0, "session #2 already holds")
		if !mapsEqual(sessionFiles(t, one), wasOne) || !mapsEqual(sessionFiles(t, two), wasTwo) {
			t.Fatal("a refused takeover changed a session's files")
		}
	})

	for name, tc := range map[string]struct {
		token  func(t *testing.T, r *tkStartRig) string
		reason string
	}{
		"an unknown token": {func(t *testing.T, r *tkStartRig) string { return "ffffffffffff" }, "no takeover claim"},
		"an expired claim": {func(t *testing.T, r *tkStartRig) string {
			return r.claim(t, func(c *wsops.TakeoverClaim) { c.MadeAt = time.Now().Add(-11 * time.Minute) })
		}, "expired"},
		"a claim whose session has another owner": {func(t *testing.T, r *tkStartRig) string {
			return r.claim(t, func(c *wsops.TakeoverClaim) { c.HarnessID = "someone-else" })
		}, "another agent"},
		"a used claim": {func(t *testing.T, r *tkStartRig) string {
			token := r.claim(t, nil)
			if _, err := wsops.UseTakeoverClaim(r.dir, token, time.Now()); err != nil {
				t.Fatal(err)
			}
			return token
		}, "already used"},
	} {
		t.Run(name+" changes nothing", func(t *testing.T) {
			r := newTakeoverStartRig(t, "OMP", nil)
			r.oldOwnerLive()
			refused(t, r, tc.token(t, r), "Claude Code", 0, tc.reason)
		})
	}

	t.Run("an empty token is refused and starts no session", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", nil)
		folders, madeNames := r.sessionFolders(t), len(r.wa.madeNames)
		code, out, errOut := r.startAs(t, "Claude Code", "")
		if code != 1 || !strings.Contains(errOut, "12 hex") {
			t.Fatalf("exit %d (out %q err %q), want the token shape refusal", code, out, errOut)
		}
		if got := r.sessionFolders(t); !slices.Equal(got, folders) || len(r.wa.madeNames) != madeNames {
			t.Fatalf("an empty token made a session or group: folders %v then %v, groups %d then %d", folders, got, madeNames, len(r.wa.madeNames))
		}
	})

	t.Run("a caller that cannot be found asks no stop and leaves the owner alive", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", nil)
		r.noCaller = true
		r.oldOwnerLive()
		refused(t, r, r.claim(t, nil), "Claude Code", 0, "cannot find this Claude Code")
		if _, ok := r.procs[oldOwnerPid]; !ok {
			t.Fatal("the old agent's process is gone after a refused takeover")
		}
	})

	// A takeover moves one session and nothing else, so a flag that asks for more is a usage
	// error, and it must come before the claim is spent.
	for name, extra := range map[string][]string{
		"--launch":             {"--launch", "g/abcdef012345"},
		"--new":                {"--new"},
		"--dispatcher":         {"--dispatcher", "OMP"},
		"--replace-dispatcher": {"--replace-dispatcher", "1"},
		"--workspace":          {"--workspace"},
		"--replace-app":        {"--replace-app"},
		"a label":              {"some-label"},
	} {
		t.Run("--takeover with "+name+" is a usage error and keeps the claim", func(t *testing.T) {
			r := newTakeoverStartRig(t, "OMP", nil)
			token := r.claim(t, nil)
			folders := r.sessionFolders(t)
			args := append([]string{"start", "--takeover", token, "--harness", "OMP", "--harness-id", "new-id"}, extra...)
			code, out, errOut := runTestCLI(t, r.dir, args...)
			if code != 2 || !strings.Contains(errOut, "usage:") {
				t.Fatalf("exit %d (out %q err %q), want a usage error", code, out, errOut)
			}
			if got := r.sessionFolders(t); !slices.Equal(got, folders) {
				t.Fatalf("a refused start made a session: %v then %v", folders, got)
			}
			if _, err := wsops.UseTakeoverClaim(r.dir, token, time.Now()); err != nil {
				t.Fatalf("the usage error spent the takeover claim: %v", err)
			}
		})
	}

	// An omp owner that no process proves dead is checked in omp's own lease, so these rows hold
	// another omp process in the way and let the lease speak.
	ompLease := func(t *testing.T, lease string, leaseErr error, answer func(r *tkStartRig) (daemonapi.Response, string)) *tkStartRig {
		t.Helper()
		r := newTakeoverStartRig(t, "OMP", answer)
		useFakeLease(t, lease, leaseErr)
		r.procs[9000500] = fakeProc{ppid: 1, command: "bun /opt/omp/bin/omp --yolo", start: r.old.start}
		return r
	}

	t.Run("an omp owner with a free lease is gone, so no stop is asked and the session moves", func(t *testing.T) {
		r := ompLease(t, `{"held":[],"unknown":[]}`, nil, nil)
		code, out, errOut := r.startAs(t, "Claude Code", r.claim(t, nil))
		if code != 0 || len(r.stops) != 0 || r.owner(t) != "new-id" {
			t.Fatalf("exit %d stops %v owner %q (out %q err %q), want a move with no stop", code, r.stops, r.owner(t), out, errOut)
		}
	})

	t.Run("an omp owner with a held lease is asked to stop", func(t *testing.T) {
		r := ompLease(t, `{"held":["old-id"],"unknown":[]}`, nil, func(*tkStartRig) (daemonapi.Response, string) {
			return daemonapi.Response{Error: "the old agent is busy"}, "the old agent is busy"
		})
		refused(t, r, r.claim(t, nil), "Claude Code", 1, "the old agent is busy")
	})

	t.Run("an omp owner whose lease nobody can read keeps its session and is not stopped", func(t *testing.T) {
		r := ompLease(t, "", errors.New("exit status 1"), nil)
		refused(t, r, r.claim(t, nil), "Claude Code", 0, "cannot tell whether the old agent lives")
	})

	// A Codex owner is read from its thread lock. The rig makes session 1 a Codex thread in its
	// own home, and the caller another thread in another home.
	codexStart := func(t *testing.T, r *takeoverRig, stopAnswer func() (daemonapi.Response, string)) (stops *[]int, token string) {
		t.Helper()
		stops = new([]int)
		old := lifecycle.AskTakeoverStop
		lifecycle.AskTakeoverStop = func(_ *clienv.Env, n int, _ string) (daemonapi.Response, string) {
			*stops = append(*stops, n)
			if stopAnswer == nil {
				return daemonapi.Response{OK: true}, ""
			}
			return stopAnswer()
		}
		t.Cleanup(func() { lifecycle.AskTakeoverStop = old })
		claim := wsops.TakeoverClaim{Token: tkToken, Session: 1, HarnessID: "thread-1", Harness: "Codex", Terminal: "tmux", MadeAt: time.Now()}
		if err := wsops.SaveTakeoverClaim(r.dir, claim); err != nil {
			t.Fatal(err)
		}
		return stops, claim.Token
	}
	codexRun := func(t *testing.T, r *takeoverRig, token string) (int, string, string) {
		t.Helper()
		return runTestCLI(t, r.dir, "start", "--takeover", token, "--harness", "Codex", "--harness-id", "thread-2")
	}

	t.Run("a Codex owner that holds its thread lock is asked to stop, and a refusal keeps the session", func(t *testing.T) {
		r := newTakeoverRig(t)
		t.Cleanup(holdThreadLock(t, r.oldHome, "thread-1"))
		before := r.binding(t)
		stops, token := codexStart(t, r, func() (daemonapi.Response, string) {
			return daemonapi.Response{Error: "the old agent is busy"}, "the old agent is busy"
		})
		code, out, errOut := codexRun(t, r, token)
		if code != 1 || !strings.Contains(errOut, "the old agent is busy") || !slices.Equal(*stops, []int{1}) {
			t.Fatalf("exit %d stops %v (out %q err %q), want a refusal after one stop", code, *stops, out, errOut)
		}
		if got := r.binding(t); got != before {
			t.Fatalf("a refused takeover moved the session: %q then %q", before, got)
		}
	})

	t.Run("a Codex owner that lets go of its thread lock after the stop is replaced", func(t *testing.T) {
		r := newTakeoverRig(t)
		release := holdThreadLock(t, r.oldHome, "thread-1")
		t.Cleanup(release)
		stops, token := codexStart(t, r, func() (daemonapi.Response, string) {
			release()
			return daemonapi.Response{OK: true}, ""
		})
		code, out, errOut := codexRun(t, r, token)
		if code != 0 || !slices.Equal(*stops, []int{1}) {
			t.Fatalf("exit %d stops %v (out %q err %q), want the takeover after one stop", code, *stops, out, errOut)
		}
		if got, want := r.binding(t), "thread-2 in "+r.newHome; got != want {
			t.Fatalf("binding %q, want %q", got, want)
		}
	})

	t.Run("a Codex owner with a free thread lock is gone, so no stop is asked", func(t *testing.T) {
		r := newTakeoverRig(t)
		stops, token := codexStart(t, r, nil)
		code, out, errOut := codexRun(t, r, token)
		if code != 0 || len(*stops) != 0 {
			t.Fatalf("exit %d stops %v (out %q err %q), want the takeover with no stop", code, *stops, out, errOut)
		}
		if got, want := r.binding(t), "thread-2 in "+r.newHome; got != want {
			t.Fatalf("binding %q, want %q", got, want)
		}
	})

	t.Run("a Codex owner with no home on record cannot be checked and is not stopped", func(t *testing.T) {
		r := newTakeoverRig(t)
		if err := os.Remove(filepath.Join(r.dir, "sessions", "1", "codex-home")); err != nil {
			t.Fatal(err)
		}
		stops, token := codexStart(t, r, nil)
		code, out, errOut := codexRun(t, r, token)
		if code != 1 || !strings.Contains(errOut, "cannot tell whether the old agent lives") || len(*stops) != 0 {
			t.Fatalf("exit %d stops %v (out %q err %q), want a refusal with no stop", code, *stops, out, errOut)
		}
	})

	t.Run("a claim works for one start only", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", nil)
		token := r.claim(t, nil)
		if code, out, errOut := r.startAs(t, "Claude Code", token); code != 0 {
			t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
		}
		if code, _, errOut := r.startAs(t, "Claude Code", token); code != 1 || !strings.Contains(errOut, "already used") {
			t.Fatalf("second start: exit %d (%q), want the used refusal", code, errOut)
		}
	})
	// The new agent is told where its context is: paths only, after the move.
	t.Run("a takeover names the context files that exist and tells the agent to read them", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", nil)
		home := t.TempDir()
		t.Setenv("HOME", home)
		d := filepath.Join(r.dir, "sessions", "1")
		statedir.WriteFile(filepath.Join(d, "harness-id"), tkOldUUID+"\n")
		transcript := filepath.Join(home, ".omp", "agent", "sessions", "work", "2026-11-27_"+tkOldUUID+".jsonl")
		files := map[string]string{
			filepath.Join(d, "handoff.md"):             "SECRET-HANDOFF-BODY",
			transcript:                                 "SECRET-TRANSCRIPT-BODY",
			filepath.Join(d, "delivered-orders.jsonl"): "SECRET-ORDER-BODY",
		}
		for path, body := range files {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		token := r.claim(t, func(c *wsops.TakeoverClaim) { c.HarnessID = tkOldUUID })
		code, out, errOut := r.startAs(t, "Claude Code", token)
		if code != 0 {
			t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		want := []string{
			"Handoff from the old agent: " + filepath.Join(d, "handoff.md"),
			"Old conversation transcript: " + transcript,
			"Group WhatsApp history: " + filepath.Join(d, "delivered-orders.jsonl"),
			wsops.TakeoverReadLine,
		}
		got := lines
		if len(got) > len(want) {
			got = got[len(got)-len(want):]
		}
		if !slices.Equal(got, want) {
			t.Fatalf("context lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if strings.Contains(out, "SECRET") {
			t.Fatalf("the start printed file contents: %q", out)
		}
	})

	t.Run("a takeover with no context files prints no context lines", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", nil)
		t.Setenv("HOME", t.TempDir())
		code, out, errOut := r.startAs(t, "Claude Code", r.claim(t, nil))
		if code != 0 {
			t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
		}
		if strings.Contains(out, wsops.TakeoverReadLine) || strings.Contains(out, "handoff") || strings.Contains(out, "transcript") || strings.Contains(out, "history") {
			t.Fatalf("a takeover with nothing to read still printed context lines: %q", out)
		}
	})

	t.Run("a takeover names only the context file that exists", func(t *testing.T) {
		r := newTakeoverStartRig(t, "OMP", nil)
		t.Setenv("HOME", t.TempDir())
		d := filepath.Join(r.dir, "sessions", "1")
		statedir.WriteFile(filepath.Join(d, "handoff.md"), "a handoff\n")
		code, out, errOut := r.startAs(t, "Claude Code", r.claim(t, nil))
		if code != 0 {
			t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
		}
		if !strings.Contains(out, filepath.Join(d, "handoff.md")) || !strings.Contains(out, wsops.TakeoverReadLine) {
			t.Fatalf("the handoff is not named: %q", out)
		}
		if strings.Contains(out, "transcript") || strings.Contains(out, "history") {
			t.Fatalf("a file that does not exist was named: %q", out)
		}
	})
}

const tkOldUUID = "3f2b8c1e-4d5a-4e6f-8a9b-0c1d2e3f4a5b"

// wsops.TakeoverContext finds the files of each harness's own store, and only where they are.
func TestTakeoverContext(t *testing.T) {
	const codexThread = "019a1b2c-3d4e-7f80-9a1b-2c3d4e5f6a7b"
	touch := func(t *testing.T, path string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	transcript := func(lines []string) string {
		for _, l := range lines {
			if rest, ok := strings.CutPrefix(l, "Old conversation transcript: "); ok {
				return rest
			}
		}
		return ""
	}
	cases := []struct {
		name, harness, id string
		// make creates the store file and gives its path, or "" for a store with no file.
		make func(t *testing.T, home, config, codexHome string) string
		// codexHome is passed as the old Codex home; empty means the session had none.
		noHome bool
	}{
		{name: "Claude Code under its config folder", harness: "Claude Code", id: tkOldUUID, make: func(t *testing.T, home, config, _ string) string {
			return touch(t, filepath.Join(config, "projects", "-work-repo", tkOldUUID+".jsonl"))
		}},
		{name: "Claude Code with no transcript", harness: "Claude Code", id: tkOldUUID},
		{name: "Claude Code with an id that is no uuid", harness: "Claude Code", id: "*", make: func(t *testing.T, home, config, _ string) string {
			touch(t, filepath.Join(config, "projects", "-work-repo", "anything.jsonl"))
			return ""
		}},
		{name: "Codex under its old home", harness: "Codex", id: codexThread, make: func(t *testing.T, home, config, codexHome string) string {
			return touch(t, filepath.Join(codexHome, "sessions", "2026", "11", "27", "rollout-2026-11-27T10-00-00-"+codexThread+".jsonl"))
		}},
		{name: "Codex with no home on record", harness: "Codex", id: codexThread, noHome: true, make: func(t *testing.T, home, config, codexHome string) string {
			// A search with no home must not look in the working folder.
			t.Chdir(t.TempDir())
			touch(t, filepath.Join("sessions", "2026", "11", "27", "rollout-2026-11-27T10-00-00-"+codexThread+".jsonl"))
			return ""
		}},
		{name: "OMP under its own store", harness: "OMP", id: tkOldUUID, make: func(t *testing.T, home, config, _ string) string {
			return touch(t, filepath.Join(home, ".omp", "agent", "sessions", "--work--", "2026-11-27T10-00-00_"+tkOldUUID+".jsonl"))
		}},
		{name: "pi under its own store", harness: "pi", id: tkOldUUID, make: func(t *testing.T, home, config, _ string) string {
			return touch(t, filepath.Join(home, ".pi", "agent", "sessions", "--work--", "2026-11-27T10-00-00_"+tkOldUUID+".jsonl"))
		}},
		{name: "OMP does not read pi's store", harness: "OMP", id: tkOldUUID, make: func(t *testing.T, home, config, _ string) string {
			touch(t, filepath.Join(home, ".pi", "agent", "sessions", "--work--", "2026-11-27T10-00-00_"+tkOldUUID+".jsonl"))
			return ""
		}},
		{name: "a harness whose store is unknown", harness: "OpenCode", id: "ses_abc123", make: func(t *testing.T, home, config, _ string) string {
			touch(t, filepath.Join(home, ".local", "share", "opencode", "ses_abc123.json"))
			return ""
		}},
		{name: "the generic agent", harness: "Agent", id: tkOldUUID, make: func(t *testing.T, home, config, _ string) string {
			touch(t, filepath.Join(home, tkOldUUID+".jsonl"))
			return ""
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home, config, codexHome := t.TempDir(), t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("CLAUDE_CONFIG_DIR", config)
			d := t.TempDir()
			want := ""
			if tc.make != nil {
				want = tc.make(t, home, config, codexHome)
			}
			oldHome := codexHome
			if tc.noHome {
				oldHome = ""
			}
			lines := wsops.TakeoverContext(d, tc.harness, tc.id, oldHome)
			if got := transcript(lines); got != want {
				t.Fatalf("transcript %q, want %q (lines %q)", got, want, lines)
			}
			if want == "" && len(lines) != 0 {
				t.Fatalf("lines %q, want none when nothing exists", lines)
			}
			if want != "" && (len(lines) != 2 || lines[1] != wsops.TakeoverReadLine) {
				t.Fatalf("lines %q, want the transcript and the read line", lines)
			}
		})
	}

	t.Run("the handoff and the group history are named whatever the harness", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
		d := t.TempDir()
		handoff, history := touch(t, filepath.Join(d, "handoff.md")), touch(t, filepath.Join(d, "delivered-orders.jsonl"))
		want := []string{"Handoff from the old agent: " + handoff, "Group WhatsApp history: " + history, wsops.TakeoverReadLine}
		if got := wsops.TakeoverContext(d, "OpenCode", "ses_abc123", ""); !slices.Equal(got, want) {
			t.Fatalf("lines %q, want %q", got, want)
		}
	})
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

const tkToken = "a1b2c3d4e5f6"
