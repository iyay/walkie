package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/daemonapi"
	"walkie/internal/harnesskit"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// Claude Code writes its first effort only after the tool call that ran the start has ended. A
// start takes a few seconds, so 30 looks, one second apart, cover a slow one too.
const (
	effortLooks = 30
	effortPause = time.Second
)

// sessionStarted is the daemon request a start sends once its group is ready, so the group can
// hear what runs in it.
func (s *server) sessionStarted(r wire.Request) daemonapi.Response {
	n, ok := statedir.ParseSession(r.Parts["session"])
	if !ok || readRunning(statedir.SessionDir(s.dir, n)).group == "" {
		return daemonapi.Fail("sessionstarted needs a session with a group")
	}
	asked := askedEffort(r)
	return daemonapi.Response{After: func() daemonapi.Response {
		s.sayStarted(n, asked)
		return daemonapi.Response{OK: true}
	}}
}

// askedEffort is the effort the user asked for. It comes from a request and ends up in a group,
// so only a known effort word is kept. Any other value is dropped.
func askedEffort(r wire.Request) string {
	if asked := r.Parts["asked"]; slices.Contains(harnesskit.EffortWords, asked) {
		return asked
	}
	return ""
}

func (s *server) tellStarted(n int, asked string) { s.tellRunning(n, "started by", asked) }

// tellRunning says in session n's group which agent runs there, on which model and effort. how is
// what that agent did, like "started by". The wait for the effort can take half a minute, so it
// runs in the background and holds no lock.
func (s *server) tellRunning(n int, how, asked string) {
	s.posts.Add(1)
	s.background(func() {
		defer s.posts.Done()
		agent, ok := s.awaitEffort(statedir.SessionDir(s.dir, n))
		if !ok {
			return
		}
		if r := s.handle(wire.Request{Cmd: "send", To: agent.group, Text: runningNotice(n, how, agent, asked)}); !r.OK {
			fmt.Fprintf(os.Stderr, "walkie: session #%d: its group did not hear what runs there: %s\n", n, brief.Line(r.Error))
		}
	})
}

// runningAgent is what a session folder says about the agent that runs the session.
type runningAgent struct{ group, harness, id, codexHome, model string }

func readRunning(d string) runningAgent {
	read := func(name string) string { return strings.TrimSpace(statedir.SessionFile(d, name)) }
	return runningAgent{read("group"), read("harness"), read("harness-id"), read("codex-home"), read("model")}
}

// named says whether walkie knows the agent's model. A start that was told none saves "unknown".
func (a runningAgent) named() bool { return a.model != "" && a.model != "unknown" }

// pauseForEffort waits until the next look, and says no at once when the daemon stops. The line
// then goes out with what is known, since no look comes after it.
func (s *server) pauseForEffort() bool {
	select {
	case <-s.quit:
		return false
	case <-time.After(effortPause):
		return true
	}
}

// awaitEffort reads the agent of session folder d, and looks for its effort when the start found
// none. An effort it finds is saved, so /context shows it too. ok is false when the session
// closed or got another conversation during the wait: the line would then be about nobody.
func (s *server) awaitEffort(d string) (agent runningAgent, ok bool) {
	agent = readRunning(d)
	first := agent
	for range effortLooks {
		if _, has := harnesskit.SplitEffort(agent.model); has != "" || !agent.named() {
			break
		}
		effort := harnesskit.RunningEffort(agent.harness, agent.id, agent.codexHome)
		if effort == "" && !s.effortPause() {
			break
		}
		// The look and the pause both take time, so the folder is read again before it is used.
		agent = readRunning(d)
		if agent.group != first.group || agent.harness != first.harness || agent.id != first.id {
			return runningAgent{}, false
		}
		if effort != "" {
			agent.model = harnesskit.WithEffort(agent.model, effort)
			if err := statedir.WriteFile(filepath.Join(d, "model"), agent.model+"\n"); err != nil {
				fmt.Fprintln(os.Stderr, "walkie: the effort of a session was not saved:", err)
			}
		}
	}
	return agent, true
}

// runningNotice is the line that tells a group which agent runs in it now. It names the model only
// when walkie knows it. It says what the user asked for only when the model ends in another effort
// word: with no effort word there, walkie cannot tell what runs, so it claims no mismatch.
func runningNotice(n int, how string, agent runningAgent, asked string) string {
	text := fmt.Sprintf("*walkie:* Session #%d %s %s", n, how, agent.harness)
	if !agent.named() {
		return text + "."
	}
	text += " · " + brief.Line(agent.model)
	if _, runs := harnesskit.SplitEffort(agent.model); asked != "" && runs != "" && asked != runs {
		text += " (asked " + asked + ")"
	}
	return text + "."
}
