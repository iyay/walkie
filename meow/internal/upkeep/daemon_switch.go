package upkeep

import (
	"context"
	"fmt"
	"os"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// Seams for the daemon switch. A test replaces them, so it never needs a real daemon to be
// slow or stuck, and never signals a process.
var (
	// DaemonAsk sends one request to the daemon on the socket.
	DaemonAsk = func(c *clienv.Env, r wire.Request) (daemonapi.Response, error) { return c.Ask(r) }
	// DaemonAnswers says whether a daemon accepts a connection on the socket.
	DaemonAnswers = func(c *clienv.Env) bool { return platform.ProbeDaemon(context.Background(), c.Socket()) }
	// DaemonQuitWait is how long daemon off waits for a daemon to let go of its lock, after a
	// quit or for one that has no socket yet. It is longer than the daemon's exit budget, so a
	// stop that waits that whole budget still reads as stopped.
	DaemonQuitWait = 8 * time.Second
)

// DaemonSwitch turns the daemon off or on, or says what state it is in. It never loads,
// unloads or deletes the login agent: that is what "walkie login" owns.
func DaemonSwitch(c *clienv.Env, word string) int {
	switch word {
	case "off":
		return daemonOff(c)
	case "on":
		return daemonOn(c)
	}
	return daemonStatus(c)
}

// daemonOff writes the off mark first, so nothing starts the daemon again, then stops the
// one that runs. If the mark cannot be written the daemon is left alone: stopping it with no
// mark would let the next command start it again and hide the failure.
func daemonOff(c *clienv.Env) int {
	if err := os.MkdirAll(c.Dir, 0700); err != nil {
		fmt.Fprintf(c.Err, "walkie daemon: cannot make the state folder, the daemon keeps running: %v\n", err)
		return 1
	}
	// A mark the daemon wrote keeps its reason, so off and then on cannot clear a ban early.
	if st, off := platform.ReadOffMark(c.Dir); !off || st.Reason == "" {
		if err := os.WriteFile(clienv.OffMark(c), nil, 0600); err != nil {
			fmt.Fprintf(c.Err, "walkie daemon: cannot write the off mark, the daemon keeps running: %v\n", err)
			return 1
		}
	}
	// Stopped means the daemon let go of its lock. A daemon that is still starting or already
	// exiting holds it with no socket, so the socket alone never says off. A daemon that
	// answers is asked to quit once; the off mark keeps a new one from starting meanwhile.
	asked := false
	deadline := time.Now().Add(DaemonQuitWait)
	for {
		answers := DaemonAnswers(c)
		if answers && !asked {
			resp, err := DaemonAsk(c, wire.Request{Cmd: "quit"})
			if err != nil || !resp.OK {
				reason := resp.Error
				if err != nil {
					reason = err.Error()
				}
				fmt.Fprintf(c.Err, "walkie daemon: the off mark is set, but the daemon would not quit: %s\n", reason)
				return 1
			}
			asked = true
			deadline = time.Now().Add(DaemonQuitWait)
			continue
		}
		var lockErr error
		if !answers {
			release, err := platform.HoldStoppedDaemon(c.Dir)
			if err == nil {
				release()
				break
			}
			lockErr = err
		}
		if time.Now().After(deadline) {
			if answers {
				fmt.Fprintln(c.Err, "walkie daemon: the off mark is set, but the daemon still answers after quit")
			} else {
				fmt.Fprintf(c.Err, "walkie daemon: the off mark is set, but the daemon has not exited: %v\n", lockErr)
			}
			return 1
		}
		time.Sleep(50 * time.Millisecond)
	}
	clearStaleLid(c)
	if !asked {
		fmt.Fprintln(c.Out, "walkie daemon: off (no daemon was running)")
		return 0
	}
	fmt.Fprintln(c.Out, "walkie daemon: off")
	return 0
}

// clearStaleLid clears a lid hold that a dead daemon left behind. Call it only once no daemon
// answers, since a running daemon owns its hold. A failure is only reported: the daemon is
// off either way.
func clearStaleLid(c *clienv.Env) {
	if err := platform.ReleaseStaleLid(c.Dir); err != nil {
		fmt.Fprintf(c.Err, "walkie daemon: cannot clear a stale lid hold (sudo pmset -a disablesleep 0 clears it by hand): %v\n", err)
	}
}

// daemonOn clears the off mark. With a login agent file it asks the service manager to start
// the daemon now; without one, the next command that needs the daemon starts it. A ban that
// has not ended keeps the mark: WhatsApp would only refuse the link again until then.
func daemonOn(c *clienv.Env) int {
	if st, off := platform.ReadOffMark(c.Dir); off && st.BanHolds(time.Now()) {
		fmt.Fprintln(c.Err, st.Line(time.Now()))
		return 1
	}
	if err := os.Remove(clienv.OffMark(c)); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(c.Err, "walkie daemon: cannot clear the off mark: %v\n", err)
		return 1
	}
	agent, err := LoginFile(LoginPlanFor())
	if err != nil || !statedir.FileExists(agent) {
		fmt.Fprintln(c.Out, "walkie daemon: on (the next command that needs the daemon starts it)")
		return 0
	}
	start := platform.StartCommand()
	if err := LoginRunner(start[0], start[1:]...); err != nil {
		fmt.Fprintf(c.Err, "walkie daemon: the off mark is cleared, but the login agent did not start: %v\n", err)
		fmt.Fprintln(c.Err, "walkie daemon: the next command that needs the daemon starts it")
		return 1
	}
	fmt.Fprintln(c.Out, "walkie daemon: on")
	return 0
}

// daemonStatus says what the three parts of the switch are: the mark, the login agent file
// and the daemon. It changes nothing.
func daemonStatus(c *clienv.Env) int {
	mark := "not set"
	if st, off := platform.ReadOffMark(c.Dir); off {
		mark = "set"
		if st.Reason != "" {
			mark += " (" + st.Line(time.Now()) + ")"
		}
	}
	agent := "not installed"
	if path, err := LoginFile(LoginPlanFor()); err == nil && statedir.FileExists(path) {
		agent = "installed"
	}
	daemon := "not answering"
	if DaemonAnswers(c) {
		daemon = "answering"
	}
	fmt.Fprintf(c.Out, "off mark: %s\nlogin agent: %s\ndaemon: %s\n", mark, agent, daemon)
	return 0
}
