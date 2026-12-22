package wsops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/orderbook"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// TakeoverPaneIdle reads the pane of the session in folder d and says whether its agent sits
// idle at its prompt, with the reason when it does not. Only a pane that still runs the
// session's agent is read. A variable, because a real read needs a live terminal.
var TakeoverPaneIdle = func(ctx context.Context, d string) (bool, string) {
	pane, owned := terminals.PaneOwned(ctx, terminals.RealTermRun, d)
	if !owned {
		return false, "its pane no longer runs it"
	}
	return terminals.PaneScreenIdle(ctx, terminals.RealTermRun, pane, strings.TrimSpace(statedir.SessionFile(d, "harness")))
}

// HandoffWanted marks a session whose old agent was asked for a handoff. It holds the claim's
// token, so a later takeover never waits on an older ask.
const HandoffWanted = "handoff-wanted"

// HandoffWait is how long a takeover waits for the old agent's handoff, inside its own three
// minutes, and handoffPoll how often it looks.
var HandoffWait, handoffPoll = 150 * time.Second, 2 * time.Second

// TakeoverTypeHandoff types the handoff ask into the old agent's pane. A variable, because a
// real one needs a live terminal.
var TakeoverTypeHandoff = func(ctx context.Context, pane terminals.PaneRecord, text string) error {
	return terminals.TypeInto(ctx, terminals.RealTermRun, pane, text)
}

// AskHandoff asks session n's live, idle agent to write a handoff for the agent taking over,
// then waits for it. An old handoff goes first, so only one written now counts. It says whether
// a handoff came in time; without one the takeover goes on anyway.
func AskHandoff(dir string, n int, token string) bool {
	d := statedir.SessionDir(dir, n)
	path := filepath.Join(d, "handoff.md")
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return false
	}
	pane, ok := terminals.SessionPane(d)
	if !ok {
		return false
	}
	if err := statedir.WriteFile(filepath.Join(d, HandoffWanted), token+"\n"); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), HandoffWait+time.Minute)
	defer cancel()
	ask := fmt.Sprintf("walkie: another agent is taking over walkie session #%d. Write a handoff for it to %s: what the work is, where it stands, open questions, and the files and branches in play. Then stop and wait.", n, path)
	if err := TakeoverTypeHandoff(ctx, pane, ask); err != nil {
		os.Remove(filepath.Join(d, HandoffWanted))
		return false
	}
	return AwaitHandoff(ctx, dir, n)
}

// AwaitHandoff waits until the asked handoff exists and the old agent's pane reads idle again,
// so it is not stopped halfway through writing. With no ask on record it does not wait.
func AwaitHandoff(ctx context.Context, dir string, n int) bool {
	d := statedir.SessionDir(dir, n)
	mark := filepath.Join(d, HandoffWanted)
	if _, err := os.Stat(mark); err != nil {
		return true
	}
	defer os.Remove(mark)
	deadline := WorkerNow().Add(HandoffWait)
	for {
		if idle, _ := TakeoverPaneIdle(ctx, d); idle {
			if _, err := os.Stat(filepath.Join(d, "handoff.md")); err == nil {
				return true
			}
		}
		if !WorkerNow().Before(deadline) || !SleepWorkerWait(ctx, handoffPoll) {
			return false
		}
	}
}

// LaunchTakeover opens the new agent the way /start does, with a prompt that takes the session
// over instead of starting a new one. It records no worker, since the agent binds to the old
// session and never registers a new one.
func LaunchTakeover(dir string, w workspaces.Workspace, claim TakeoverClaim) error {
	unlock, err := LockWorkspaceLaunch(context.Background(), dir, w.ID)
	if err != nil {
		return err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
	defer cancel()
	cfg, err := launcher.LaunchCommands(dir)
	if err != nil {
		return err
	}
	argv, why := harnesskit.TunedCommand(cfg, claim.Harness, claim.Terminal, harnesskit.LaunchTuning{Model: claim.Model, Effort: claim.Effort})
	if why != "" {
		return errors.New(why)
	}
	argv = slices.Clone(argv)
	argv[len(argv)-1] += " --takeover " + claim.Token
	cfg.Commands[claim.Harness] = argv
	backend, err := terminals.BackendFor(claim.Terminal, terminals.RealTermRun)
	if err != nil {
		return err
	}
	place, err := chatgroups.GroupLaunchPlace(ctx, dir, w, backend, claim.Terminal)
	if err != nil {
		return err
	}
	// The new agent keeps the session's role, so a dispatcher stays a dispatcher.
	role := statedir.SessionRole(statedir.SessionDir(dir, claim.Session))
	if role == "" {
		role = "worker"
	}
	spec, err := launcher.AgentSpec(cfg, claim.Harness, w.Root, w.ID, role, "")
	if err != nil {
		return err
	}
	spec.Env[TakeoverEnv] = claim.Token
	if path := launcher.LoadLoginPath(dir); path != "" {
		spec.Env["PATH"] = path
	}
	_, err = backend.Launch(ctx, place, spec)
	return err
}

// TakeoverLiveness says whether session n's agent still lives, the way a takeover start reads
// it. A variable, so a test never reads the processes of the machine it runs on.
var TakeoverLiveness = func(dir string, n int) harnessrt.OwnerLive {
	return harnessrt.TakeoverOwnerLive(&clienv.Env{Dir: dir}, n)
}

// OwnerRefusal says why session n's agent cannot be replaced now. A live agent is taken only
// while it sits idle in a pane walkie can read, since walkie stops it through that pane.
func OwnerRefusal(dir string, orders *orderbook.OrderBook, n int) (harnessrt.OwnerLive, string) {
	live := TakeoverLiveness(dir, n)
	switch live {
	case harnessrt.OwnerUnknown:
		return live, fmt.Sprintf("cannot tell whether the old agent lives, so #%d stays as it is.", n)
	case harnessrt.OwnerGone:
		return live, ""
	}
	d := statedir.SessionDir(dir, n)
	pane, ok := terminals.SessionPane(d)
	if !ok || pane.Backend == "" || pane.Pane == "" {
		return live, fmt.Sprintf("the old agent of #%d is alive and has no pane on record, so walkie cannot stop it.", n)
	}
	if !terminals.PaneReadable(pane) {
		return live, fmt.Sprintf("the old agent of #%d runs in %s, where walkie cannot tell it is idle.", n, pane.Backend)
	}
	if len(orders.Open(dir, n)) > 0 {
		return live, "the old agent is busy: an order is open."
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if idle, why := TakeoverPaneIdle(ctx, d); !idle {
		return live, "the old agent is busy: " + why
	}
	return live, ""
}
