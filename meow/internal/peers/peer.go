package peers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// KindPeer marks an item that came from another agent.
const KindPeer = "PEER"

// PeerCommand sends one peer message: walkie peer <from> <to> [--fyi] "<text>". With --fyi the
// message is only news and wakes nobody. With --order it asks the daemon to relay a user's
// order instead: walkie peer <from> <to> --order <id> ["<note>"].
func PeerCommand(c *clienv.Env, ctx context.Context, args []string) int {
	// A relayed order is the user's work, so it must always wake its target.
	if len(args) > 2 && slices.Contains(args[2:], "--fyi") && slices.Contains(args[2:], "--order") {
		fmt.Fprint(c.Err, "walkie peer: --fyi cannot go with --order\n")
		return 2
	}
	if len(args) >= 4 && len(args) <= 5 && args[2] == "--order" {
		return relayCommand(c, args)
	}
	quiet := len(args) == 4 && args[2] == "--fyi"
	if quiet {
		args = []string{args[0], args[1], args[3]}
	}
	if len(args) != 3 || args[2] == "--fyi" {
		fmt.Fprint(c.Err, "usage: walkie peer <from> <to> [--fyi] \"<text>\"\n")
		return 2
	}
	if _, ok := statedir.ParseSession(args[0]); !ok {
		fmt.Fprint(c.Err, "walkie peer: the sending session is a number\n")
		return 2
	}
	if _, ok := statedir.ParseSession(args[1]); !ok {
		fmt.Fprint(c.Err, "walkie peer: the receiving session is a number\n")
		return 2
	}
	parts := map[string]string{"from": args[0]}
	if quiet {
		parts["fyi"] = "1"
	}
	resp, why := c.AskText(wire.Request{Cmd: "peersend", To: args[1], Text: args[2], Parts: parts})
	if !resp.OK {
		fmt.Fprintf(c.Err, "walkie peer: %s\n", why)
		return 1
	}
	fmt.Fprintf(c.Out, "sent peer %s\n", resp.ID)
	return 0
}

// relayCommand asks the daemon to relay a user's order: walkie peer <from> <to> --order <id>
// ["<note>"].
func relayCommand(c *clienv.Env, args []string) int {
	if _, ok := statedir.ParseSession(args[0]); !ok {
		fmt.Fprint(c.Err, "walkie peer: the sending session is a number\n")
		return 2
	}
	if _, ok := statedir.ParseSession(args[1]); !ok {
		fmt.Fprint(c.Err, "walkie peer: the receiving session is a number\n")
		return 2
	}
	note := ""
	if len(args) == 5 {
		note = args[4]
	}
	resp, why := c.AskText(wire.Request{Cmd: "peersend", To: args[1], Text: note, Parts: map[string]string{"from": args[0], "order": strings.TrimSpace(args[3])}})
	if !resp.OK {
		fmt.Fprintf(c.Err, "walkie peer: %s\n", why)
		return 1
	}
	fmt.Fprintf(c.Out, "relayed order %s\n", resp.ID)
	return 0
}

// PeerAncestorLimit is how many parents above the caller the daemon looks for a harness. A
// walkie call runs under a shell or two below its agent, never far.
const PeerAncestorLimit = 8

// PeerSender finds the session that really sent a peer request. It walks up from the caller to
// the nearest process some session recorded as its harness, with the same start time, so a pid
// that a later program reused never counts. One process can own several sessions (OpenCode),
// so a claimed number picks among them; a claim outside them is refused.
func PeerSender(dir string, caller int, claimed string) (int, error) {
	if caller <= 0 {
		return 0, errors.New("peer cannot tell which process sent it")
	}
	owners := sessionsByHarnessPID(dir)
	tree := ownership.Tree()
	pid := caller
	for depth := 0; depth <= PeerAncestorLimit && pid > 1; depth++ {
		if sessions := owners[pid]; len(sessions) > 0 {
			if text, ok := ownership.StartTime(pid); ok {
				if at, ok := ownership.StartUnix(text, time.Local); ok {
					return pickSender(sessions, at, claimed)
				}
			}
			return 0, errors.New("peer cannot read when its sender started")
		}
		ppid, _, ok := tree.Look(pid)
		if !ok {
			break
		}
		pid = ppid
	}
	return 0, errors.New("peer comes from no session's harness")
}

// pickSender chooses among the sessions one process owns, by the start time they recorded and
// the number the request claims.
func pickSender(sessions []peerOwner, start int64, claimed string) (int, error) {
	var live []int
	for _, o := range sessions {
		if o.start == start {
			live = append(live, o.n)
		}
	}
	switch {
	case len(live) == 0:
		return 0, errors.New("peer comes from a process that is no longer its session's harness")
	case claimed == "" && len(live) == 1:
		return live[0], nil
	case claimed == "":
		return 0, errors.New("peer needs the sending session number")
	}
	n, err := strconv.Atoi(claimed)
	if err != nil || !slices.Contains(live, n) {
		return 0, fmt.Errorf("peer sender #%s is not a session of this harness", claimed)
	}
	return n, nil
}

// peerOwner is one session and the start time of the harness it recorded.
type peerOwner struct {
	n     int
	start int64
}

// sessionsByHarnessPID maps each recorded harness pid to the sessions that recorded it.
func sessionsByHarnessPID(dir string) map[int][]peerOwner {
	out := map[int][]peerOwner{}
	entries, err := os.ReadDir(filepath.Join(dir, "sessions"))
	if err != nil {
		return out
	}
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if err != nil || n <= 0 {
			continue
		}
		if rec, ok := ownership.SessionHarnessPID(filepath.Join(dir, "sessions", e.Name())); ok {
			out[rec.Pid] = append(out[rec.Pid], peerOwner{n: n, start: rec.Start})
		}
	}
	return out
}
