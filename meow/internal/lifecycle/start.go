package lifecycle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/installer"
	"walkie/internal/peers"
	"walkie/internal/phonestart"
	"walkie/internal/platform"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// Start registers this session under the lowest free number and prints it. The number is
// taken by making its folder, which is atomic, so two starts can never both win it.
func Start(c *clienv.Env, ctx context.Context, args []string) int {
	chatgroups.NoteRexIfInside(c)
	chatgroups.NoteLoginPath(c)
	usage := func() int {
		fmt.Fprint(c.Err, "usage: walkie start [--harness <name>] [--harness-id <id>] [--model <model>] [--dispatcher <harness>] [--replace-dispatcher <session>] [--new] [--workspace] [--replace-app] [--launch <group>/<token>] [--takeover <token>] [label]\n")
		return 2
	}
	label := workspaces.ProjectName()
	var name, id, model, launchClaim, takeoverToken, dispatcher string
	var replace int
	var hasName, hasID, newOnly, provision, replaceApp, hasTakeover bool
	var words []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--new":
			newOnly = true
		case a == "--dispatcher" || a == "--coordinator":
			// The user's answer to which harness dispatches for the workspace. It is not --harness,
			// which names the harness this start itself runs in. The old flag name still works.
			if i+1 >= len(args) {
				return usage()
			}
			i++
			dispatcher = args[i]
		case a == "--replace-dispatcher" || a == "--replace-coordinator":
			// The user confirmed that this one live dispatcher session may be ended and
			// replaced. A number that is not that session at the time of the check changes nothing.
			if i+1 >= len(args) {
				return usage()
			}
			i++
			n, ok := statedir.ParseSession(args[i])
			if !ok {
				return usage()
			}
			replace = n
		case a == "--workspace":
			provision = true
		case a == "--launch":
			if i+1 >= len(args) {
				return usage()
			}
			i++
			launchClaim = args[i]
		case a == "--takeover":
			if i+1 >= len(args) {
				return usage()
			}
			i++
			takeoverToken, hasTakeover = args[i], true
		case a == "--replace-app":
			// The user asked to make the app this start runs in the workspace's app.
			replaceApp = true
		case a == "--harness":
			if i+1 >= len(args) {
				return usage()
			}
			i++
			name, hasName = args[i], true
		case a == "--harness-id":
			if i+1 >= len(args) {
				return usage()
			}
			i++
			id, hasID = args[i], true
		case a == "--model":
			if i+1 >= len(args) {
				return usage()
			}
			i++
			// The model is one line of the pin, so it can hold no break, and an empty value
			// would pin nothing useful. Every other control rune makes the daemon refuse the
			// whole status, which would leave the group with no pin at all.
			if strings.TrimSpace(args[i]) == "" ||
				strings.ContainsFunc(args[i], unicode.IsControl) ||
				strings.ContainsAny(args[i], "\u2028\u2029") {
				return usage()
			}
			model = args[i]
		case strings.HasPrefix(a, "--"):
			return usage()
		default:
			words = append(words, a)
		}
	}
	if len(words) > 1 {
		return usage()
	}
	// A takeover moves one session and does nothing else. Any flag that asks for more is refused
	// here, before a launch claim or the takeover claim is spent.
	if hasTakeover && (launchClaim != "" || newOnly || dispatcher != "" || replace != 0 || provision || replaceApp || len(words) > 0) {
		return usage()
	}
	// A word after the flags is still accepted so old calls do not fail, but the group is named
	// after the project; a rename is the only way to change it.
	ident, err := harnessrt.NamedIdentity(name, hasName, id, hasID)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie start: %v\n", err)
		return 2
	}
	// A native app's new conversation binds to the phone group its launch claim names. It is a
	// new session by nature, so it never takes an older one back.
	if launchClaim != "" {
		if err := chatgroups.UseNativeClaim(c, ident, launchClaim); err != nil {
			fmt.Fprintf(c.Err, "walkie start: %v\n", err)
			return 1
		}
		newOnly = true
	}
	if err := c.Ensure(ctx); err != nil {
		if errors.Is(err, platform.ErrMeowOff) {
			// The error names the reason when the daemon turned itself off.
			fmt.Fprintln(c.Err, err.Error())
			return 1
		}
		fmt.Fprintln(c.Err, "no session group: the walkie daemon is unavailable or unlinked")
		return 1
	}
	// A takeover moves one named session to this agent. It makes no session and no group, so it
	// goes before every path below that does.
	if hasTakeover {
		return StartTakeover(c, ident, takeoverToken, model)
	}
	// An agent a /new fallback launched takes over the session it was started for.
	if n, ok := queue.BindLaunchedSession(c, ident); ok {
		fmt.Fprintln(c.Out, n)
		peers.PrintStartBoard(c, n)
		return 0
	}
	// Every start that goes on also settles and brings up the workspace dispatcher, including
	// one that returns an existing session number below. A start walkie proves it launched, or
	// one in a workspace that saved its harness, goes on without a question.
	// self is set when this start's own session is to be the workspace dispatcher.
	self := false
	settle := func(bound int) int {
		internal, managed := phonestart.InternalStart(c, launchClaim, bound)
		code, takes := phonestart.SettleDispatcher(c, ctx, dispatcher, replace, ident.Name, internal)
		if code != 0 {
			return code
		}
		// The caller is the dispatcher, so no other agent is launched to be one.
		if takes {
			self = true
			return 0
		}
		// A workspace launch owns its dispatcher; only other starts bring one up.
		if !managed {
			wsops.EnsureDispatcher(c, ctx)
		}
		return 0
	}
	// A harness session that already owns a legacy session keeps it: a bare start returns that
	// number and creates nothing. Only an explicit --new makes another session.
	// A managed agent that starts again gets its own session back too. Only a session bound to
	// another workspace is not handed to a managed launch: that one must register its own.
	if !newOnly && ident.ID != "" {
		launchedFor := strings.TrimSpace(os.Getenv("WALKIE_WORKSPACE"))
		// A managed launch only gets back a session that recorded the same launch: workspace,
		// role and launch token, all written by that session's own start and never changed.
		// Agents of one workspace can share a harness id, and a dispatcher is the only one of
		// its role, so these three tell them apart without the workspace record, which a prune
		// or a stop can rewrite.
		ownSession := func(n int) bool {
			if launchedFor == "" {
				return true
			}
			d := c.SessionDir(n)
			role := statedir.CanonicalRole(os.Getenv("WALKIE_ROLE"))
			if strings.TrimSpace(statedir.SessionFile(d, workspaces.File)) != launchedFor || statedir.SessionRole(d) != role {
				return false
			}
			// Only a worker carries a launch token; a dispatcher is the only one of its role.
			if role != "worker" {
				return true
			}
			launch := workspaces.EnvLaunch()
			if _, err := os.Stat(filepath.Join(d, workspaces.LaunchFile)); err == nil {
				return strings.TrimSpace(statedir.SessionFile(d, workspaces.LaunchFile)) == launch
			}
			// A session an older build started has no launch file. Its token then lives only in
			// the workspace record, so that entry has to name this session.
			w, err := workspaces.LoadIn(c.Dir, launchedFor)
			if err != nil || launch == "" {
				return false
			}
			i := w.WorkerIndex(launch)
			return i >= 0 && w.Workers[i].Session == n
		}
		// A conversation Claude Code moved here from a session's own takes that session along
		// first. Then LegacyBinding finds it below as the caller's own, so no second session is
		// made. Only a session it would find is moved: one it skips would leave two sessions with
		// one id. The move line waits until after the number, since up reads the number first.
		var moved bytes.Buffer
		if m := queue.ContinuedSession(c, ident); m > 0 && strings.TrimSpace(statedir.SessionFile(c.SessionDir(m), "group")) != "" && ownSession(m) {
			out := c.Out
			c.Out = &moved
			queue.FollowConversation(c, m, ident)
			c.Out = out
		}
		if n, ok := LegacyBinding(c, ident, ownSession); ok {
			// A Claude Code process in another conversation is not this session's agent, so it
			// takes nothing back, and no new session is made in its place.
			if harnessrt.RunsAnotherConversation(c, n, ident.Name, ident.ID) {
				fmt.Fprintln(c.Err, harnessrt.AnotherConversationLine(n))
				return 1
			}
			// The question comes before anything here, so a refused start leaves the bound
			// session exactly as it was.
			if code := settle(n); code != 0 {
				return code
			}
			if self {
				if code := RebindAsDispatcher(c, ctx, n, label, ident, model); code != 0 {
					return code
				}
			}
			// A relaunched agent keeps its id but runs in a new process, so the owner record
			// moves to it here, the way resume does. Otherwise the daemon calls it stopped.
			harnessrt.RefreshOwner(c, n, ident)
			// The agent may give a new model when it runs up again. Save it, so /context and
			// the next pin show the model it runs now. A failed write only leaves the old one.
			if model != "" {
				if err := statedir.WriteFile(filepath.Join(c.SessionDir(n), "model"), ResolveModel(c.SessionDir(n), model, ident)+"\n"); err != nil {
					fmt.Fprintf(c.Err, "session #%d: model not saved: %v\n", n, err)
				}
			}
			harnessrt.NoteNativeOrigin(c, n, ident, replaceApp)
			fmt.Fprintln(c.Out, n)
			c.Out.Write(moved.Bytes())
			peers.PrintStartBoard(c, n)
			if provision {
				fmt.Fprintf(c.Err, "session #%d already belongs to this harness session, so --workspace was ignored; run walkie start --new for a session in this folder's workspace\n", n)
			}
			return 0
		}
	}
	// A stale shell snapshot must not turn a phone launch into a new group.
	if strings.TrimSpace(os.Getenv("WALKIE_GROUP")) != "" && !chatgroups.StaleClaim(c) {
		if _, ok := chatgroups.BoundGroup(c, strings.TrimSpace(os.Getenv("WALKIE_WORKSPACE"))); !ok {
			fmt.Fprintln(c.Err, "walkie start: invalid phone-group claim; start from the launched agent with its original WALKIE_GROUP and WALKIE_LAUNCH; no group created")
			return 1
		}
	}
	// A new harness session first looks for the session of its harness it should take back,
	// before any number, cleanup or group. One it is sure of is taken here; else the list waits
	// for the user: resume one with its offer, or start again with --new. A start walkie
	// launched itself is never asked: nobody waits at its terminal, and its group would stay
	// unbound.
	offer := ident.ID != "" && !newOnly
	if offer {
		_, managed := phonestart.InternalStart(c, launchClaim, 0)
		offer = !managed
	}
	if offer {
		// The take says the move on stdout, but the number has to come first there, since up
		// reads it from the first line. So the move line waits until after the number.
		var moved bytes.Buffer
		out := c.Out
		c.Out = &moved
		n, release, offers, code := MatchPaused(c, ident)
		c.Out = out
		if code != 0 {
			return code
		}
		if n > 0 {
			defer release()
			return StartTakenBack(c, n, moved.String())
		}
		if len(offers) > 0 {
			harnessrt.PrintOffers(c, offers, ident, model)
			return 3
		}
	}
	// The reuse offer above comes first: a start that resumes an old session picks no
	// dispatcher, so the user is asked one thing at a time.
	if code := settle(0); code != 0 {
		return code
	}
	if err := os.MkdirAll(c.SessionsDir(), 0700); err != nil {
		fmt.Fprintf(c.Err, "cannot make the sessions folder: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(filepath.Join(c.Dir, "claimed"), 0700); err != nil {
		fmt.Fprintf(c.Err, "cannot make the claims folder: %v\n", err)
		return 1
	}
	DropOldClaims(c)
	answer := installer.CanonicalHarness(dispatcher)
	if self {
		// A new workspace is made with this harness as its dispatcher.
		answer = ident.Name
	}
	join, err := wsops.WorkspaceForStart(c, ctx, ident.Name, answer, self)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie start: %v\n", err)
		return 1
	}
	started := func(n int) int {
		harnessrt.NoteNativeOrigin(c, n, ident, replaceApp)
		// A native child that bound through its claim proves the app's launch works.
		if launchClaim != "" {
			if err := harnessrt.MarkNativeReady(c.Dir, strings.TrimSpace(os.Getenv("WALKIE_WORKSPACE")), ident.Name); err != nil {
				fmt.Fprintf(c.Err, "warning: cannot mark the %s app ready: %v\n", ident.Name, err)
			}
		}
		fmt.Fprintln(c.Out, n)
		if ws := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), workspaces.File)); self && ws != "" {
			fmt.Fprintf(c.Err, "session #%d is the dispatcher of workspace %s\n", n, ws)
		} else if join != "" {
			wsops.ReportDispatcher(c, n, join)
		}
		peers.PrintStartBoard(c, n)
		return 0
	}
	for n := 1; n <= statedir.MaxSession; n++ {
		switch Take(c, ctx, n, label, ident, model, join, self) {
		case NumberStarted:
			return started(n)
		case NumberRefused:
			return 1
		}
		// The number is held by a session whose owner is gone: clear it and take it again. A
		// session that is only quiet keeps its number and its group, and so does a paused one
		// that still has the group a resume would wake.
		if Dead(c, n) && FreeDead(c, ctx, n) == nil {
			switch Take(c, ctx, n, label, ident, model, join, self) {
			case NumberStarted:
				return started(n)
			case NumberRefused:
				return 1
			}
		}
	}
	fmt.Fprintln(c.Err, "no free session number: every session is live, paused or stale")
	return 1
}
