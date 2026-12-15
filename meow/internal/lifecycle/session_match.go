package lifecycle

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/phonestart"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// MatchPaused finds the session a fresh start of this harness takes back, so a new
// conversation in the tab of an old session gets its number and its group again. A candidate
// runs the caller's harness, has a group walkie has not left, sits in the start's workspace and
// has the caller's role; a start with no role may also take a dispatcher, but only through that
// dispatcher's own pane or tab name. The one in the caller's own pane is taken, else the one whose name the
// caller's tab still shows, else the only candidate there is, and each only when its owner is
// proven gone. Anything else comes back as the list start prints, so no group is made while a
// candidate waits.
// n is the session taken and release lets go of its takeover lock. code is not 0 when the take
// failed; the reason is already said then. A caller that already owns a session gets nothing,
// so its start works the way it always did. A start in a workspace being removed is refused
// before all of this.
func MatchPaused(c *clienv.Env, ident harnessrt.Identity) (n int, release func(), list []harnessrt.ReuseOffer, code int) {
	w, _, ok := phonestart.WorkspaceNeedingDispatcher(c, ident.Name)
	// A workspace on its way out takes nobody back. Refusing here, before the match, means no
	// old session is taken or offered, whatever its folder or pane.
	if w.Removing {
		fmt.Fprintln(c.Err, workspaces.ErrRemoving(w.ID))
		return 0, nil, nil, 1
	}
	ids := map[string]bool{ident.ID: true}
	if ident.Name == "Codex" {
		for _, v := range []string{os.Getenv("CODEX_THREAD_ID"), os.Getenv("CODEX_SESSION_ID")} {
			if v != "" {
				ids[v] = true
			}
		}
	}
	// Only sessions of the workspace this start would join or make count.
	workspace := ""
	if ok {
		workspace = w.ID
	}
	// With no workspace nothing else sets two folders apart, so a session must have started in
	// this same folder. Both sides are resolved, so two names for one folder still match.
	here := ""
	if workspace == "" {
		if cwd, err := os.Getwd(); err == nil {
			here, _ = workspaces.CanonicalDir(cwd)
		}
	}
	// A dispatcher start takes back only a dispatcher, and a worker start only a worker, so a
	// worker never ends up holding the workspace's Announcement. A start with no role is the
	// one exception, and only by place (see PlaceOnly below).
	role := statedir.CanonicalRole(os.Getenv("WALKIE_ROLE"))
	dispatcher := role == "dispatcher"
	pane := terminals.PaneFromEnv()
	left := harnessrt.LeftGroups(c)
	inPane := -1
	for m := 1; m <= statedir.MaxSession; m++ {
		d := c.SessionDir(m)
		if !c.SessionExists(m) || strings.TrimSpace(statedir.SessionFile(d, "harness")) != ident.Name {
			continue
		}
		if ids[strings.TrimSpace(statedir.SessionFile(d, "harness-id"))] {
			return 0, nil, nil, 0
		}
		group := strings.TrimSpace(statedir.SessionFile(d, "group"))
		// A group walkie left has no chat any more, so orders sent there would vanish.
		if group == "" || left[group] || strings.TrimSpace(statedir.SessionFile(d, workspaces.File)) != workspace {
			continue
		}
		// After a restart a fresh conversation in the dispatcher's tab has no WALKIE_ROLE. It may
		// take that dispatcher back, but only through its own pane or tab name.
		placeOnly := false
		if statedir.IsDispatcherRole(d) != dispatcher {
			if role != "" || !statedir.IsDispatcherRole(d) {
				continue
			}
			placeOnly = true
		}
		// A session that saved no start folder may come from any folder, so it is shown but
		// only the user can pick it.
		noStartDir := workspace == "" && strings.TrimSpace(statedir.SessionFile(d, "start-dir")) == ""
		if workspace == "" && !noStartDir && !SameStartDir(d, here) {
			continue
		}
		from, why := harnessrt.StoppedOwner(c, m)
		// A recovery is bringing this session's own conversation back, so a new one must not
		// take it first.
		if why == "" && resumeall.HasRecoveryClaim(d) {
			why = "a recovery is bringing back its own conversation"
		}
		if why == "" && noStartDir {
			why = "start folder unknown"
		}
		list = append(list, harnessrt.ReuseOffer{N: m, Label: strings.TrimSpace(statedir.SessionFile(d, "label")), Print: harnessrt.OfferPrint(m, group, from), Why: why, PlaceOnly: placeOnly})
		// The socket, session and tmux server pid count too: another tmux server, or the same
		// one after a restart, hands out the same pane ids again. A tmux record from before
		// walkie saved the server pid cannot prove it is the same server, so it never matches.
		if rec, ok := terminals.SessionPane(d); ok && pane.Pane != "" && clienv.SamePane(rec, pane) && (rec.Backend != "tmux" || rec.ServerPID != "") {
			inPane = len(list) - 1
		}
	}
	pick := inPane
	// A restored tab gets a new pane id but keeps the name walkie gave it, so the name finds it.
	// A pane id can be handed out again, but a name is walkie's own, so the name wins when the
	// two point at different sessions. Only names of the caller's own pane are read, so a
	// window shared with another session never hands over that session.
	if len(list) > 0 {
		if byTitle := TitleMatch(c, pane, list); byTitle >= 0 {
			pick = byTitle
		}
	}
	// A dispatcher found only by place is no candidate past this point.
	if pick < 0 || list[pick].Why != "" {
		list = slices.DeleteFunc(list, func(o harnessrt.ReuseOffer) bool { return o.PlaceOnly })
		if pick >= 0 {
			pick = -1
		}
		if len(list) == 1 && list[0].Why == "" {
			pick = 0
		}
	}
	// A live owner, or one walkie cannot tell about, keeps its session until the user picks.
	if pick < 0 || list[pick].Why != "" {
		return 0, nil, list, 0
	}
	m := list[pick].N
	to, moves, why := harnessrt.TakeoverTarget(c, m, ident)
	if why != "" {
		fmt.Fprintf(c.Err, "session #%d: %s; nothing changed\n", m, why)
		return 0, nil, nil, 1
	}
	// A session that names no owner has nobody to take it from, so the user picks it by hand.
	if !moves {
		return 0, nil, slices.DeleteFunc(list, func(o harnessrt.ReuseOffer) bool { return o.PlaceOnly }), 0
	}
	release, code = harnessrt.TakeOverSession(c, m, to, "")
	if code != 0 {
		return 0, nil, nil, code
	}
	return m, release, nil, 0
}
