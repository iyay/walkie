package lifecycle

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/wsops"
)

// HarnessAncestor walks up from start to the nearest harness process, and only ever answers
// with one of start's own ancestors: a broken or looping chain answers no harness at all, so
// nothing outside the chain can be signalled.
func HarnessAncestor(start int, tree platform.ProcessTree) (string, int, bool) {
	seen := map[int]bool{}
	for pid, depth := start, 0; depth < 64; depth++ {
		if pid <= 1 || seen[pid] {
			return "", 0, false
		}
		seen[pid] = true
		ppid, command, ok := tree.Look(pid)
		if !ok || ppid < 0 {
			return "", 0, false
		}
		if program := platform.ProgramOf(command); ownership.HarnessResume[program] != "" {
			return program, pid, true
		}
		if ppid == pid {
			return "", 0, false
		}
		pid = ppid
	}
	return "", 0, false
}

// Close ends a session for good: its watcher, its group and its chat, then the session itself.
// The harness keeps running; only exit closes this session and then ends the harness where it may.
func Close(c *clienv.Env, ctx context.Context, args []string) int {
	targets, ok := Targets(c, args)
	if !ok {
		fmt.Fprint(c.Err, "usage: walkie close <session number 1-99|all>\n")
		return 2
	}
	targets, code := ScopeTargets(c, "close", args, targets)
	// Each session closes on its own, so one that fails keeps only itself for a retry.
	for _, n := range targets {
		if !c.SessionExists(n) {
			fmt.Fprintf(c.Err, "session #%d does not exist\n", n)
			code = max(code, 1)
			continue
		}
		if wsops.EndSession(c, ctx, n, clienv.ParkGroup) != 0 {
			code = max(code, 1)
		}
	}
	return code
}

// closeHint points an exit refusal to walkie close, unless this shell's scope would refuse that
// close too and the hint would only send the caller round.
func closeHint(c *clienv.Env, n int) string {
	if harnessrt.CallerScope(c).Refusal(c, n) != "" {
		return ""
	}
	return fmt.Sprintf("; run walkie close %d instead", n)
}

// Exit closes the session this shell owns, then ends its harness where walkie can. A failed
// cleanup never ends the harness: the user keeps a session they can retry. A harness walkie
// may not signal keeps running, and the user ends it with its own key.
func Exit(c *clienv.Env, ctx context.Context, args []string) int {
	if len(args) == 2 && args[0] == "--status" {
		return CodexExitStatus(c, ctx, args[1])
	}
	usage := func() int {
		fmt.Fprint(c.Err, "usage: walkie exit [session number 1-99] [--harness OpenCode --harness-id <id>] | --status <operation-id>\n")
		return 2
	}
	var n int
	var name, id string
	var hasName, hasID, explicit bool
	var words []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--harness":
			// A repeated flag is a mistake, not a later value to guess between.
			if hasName || i+1 >= len(args) {
				return usage()
			}
			i++
			name, hasName = args[i], true
		case a == "--harness-id":
			if hasID || i+1 >= len(args) {
				return usage()
			}
			i++
			id, hasID = args[i], true
		case strings.HasPrefix(a, "--"):
			return usage()
		default:
			words = append(words, a)
		}
	}
	if len(words) > 1 {
		return usage()
	}
	if len(words) == 1 {
		var ok bool
		if n, ok = statedir.ParseSession(words[0]); !ok {
			return usage()
		}
		explicit = true
	}
	// Only OpenCode names its session on the command line: its plugin runs outside the client
	// process, so the invocation is the only proof of which session asks to exit.
	if hasName != hasID {
		return usage()
	}
	if hasName {
		if name != "OpenCode" {
			fmt.Fprintln(c.Err, "walkie exit: only OpenCode names its session on the command line; run walkie_exit in OpenCode")
			return 2
		}
		if !harnesskit.OpenCodeSessionID.MatchString(id) {
			fmt.Fprintf(c.Err, "walkie exit: %q is not an OpenCode session id\n", id)
			return 2
		}
	}
	tree := ExitTree()
	program, pid, found := HarnessAncestor(os.Getpid(), tree)
	mine := ""
	if hasID {
		// The paired flags are this invocation's identity, so no ancestor is needed and no
		// process is ever signalled for OpenCode.
		program, mine, found = "opencode", id, true
	} else if found {
		mine = HarnessSessionID(program)
	}
	if program == "opencode" && !hasID {
		fmt.Fprintln(c.Err, "OpenCode exit needs its plugin tool: run walkie_exit in the OpenCode session, which passes its session id")
		return 1
	}
	if explicit {
		if !c.SessionExists(n) {
			fmt.Fprintf(c.Err, "session #%d does not exist\n", n)
			return 1
		}
		bound := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "harness-id"))
		// An OpenCode exit may close only a session bound to the id it was given. A session
		// with no binding belongs to nobody it can prove. The plugin hands this text to a
		// model, so it never points at `walkie close`, which has no ownership check.
		if hasID && bound == "" {
			fmt.Fprintf(c.Err, "session #%d is not bound to an OpenCode session\n", n)
			return 1
		}
		// A session bound to another harness session is not this exit's to end. With no id of
		// its own this shell cannot prove the session is its, so it refuses too, and says which
		// of the two it is.
		if bound != "" && bound != mine {
			if mine == "" {
				fmt.Fprintf(c.Err, "session #%d is bound to harness session %s and this shell has no harness id%s\n", n, bound, closeHint(c, n))
				return 1
			}
			if hasID {
				fmt.Fprintf(c.Err, "session #%d belongs to another harness session\n", n)
				return 1
			}
			fmt.Fprintf(c.Err, "session #%d belongs to another harness session%s\n", n, closeHint(c, n))
			return 1
		}
	} else {
		// No number named: only the one session this harness owns, and only when it owns one.
		n = 0
		for i := 1; i <= statedir.MaxSession; i++ {
			if mine == "" || strings.TrimSpace(statedir.SessionFile(c.SessionDir(i), "harness-id")) != mine {
				continue
			}
			if n != 0 {
				// The plugin hands this text to a model, so it must name the tool that keeps
				// the ownership check, not `walkie close`, which has none.
				if hasID {
					fmt.Fprintln(c.Err, "two sessions belong to this OpenCode session; run walkie_exit with the session number")
					return 1
				}
				fmt.Fprintln(c.Err, "two sessions belong to this harness; close one with walkie close <n>")
				return 1
			}
			n = i
		}
	}

	nativeCodex := false
	if program == "codex" && n != 0 {
		_, native, err := harnessrt.SavedNativeApp(c.SessionDir(n))
		if err != nil {
			fmt.Fprintln(c.Err, err)
			return 1
		}
		nativeCodex = native
	}
	if program == "codex" && !nativeCodex {
		if n == 0 {
			fmt.Fprintln(c.Err, "no owned Walkie session; Codex CLI was not closed")
			return 1
		}
		if err := c.Ensure(ctx); err != nil {
			fmt.Fprintln(c.Err, err)
			return 1
		}
		resp, err := c.Ask(wire.Request{Cmd: "codexexit", To: strconv.Itoa(n), Parts: map[string]string{"thread": mine}})
		if err != nil {
			fmt.Fprintln(c.Err, "Codex exit admission unconfirmed; keep the session and inspect retained operations:", err)
			return 1
		}
		if !resp.OK {
			fmt.Fprintln(c.Err, resp.Error)
			return 1
		}
		fmt.Fprintf(c.Out, "Codex CLI exit pending: %s\nresume with: %s\nCheck with: walkie exit --status %s\nEnd this turn with exactly: %s\n", resp.ID, resp.Parts["resume"], resp.ID, resp.Parts["marker"])
		return 0
	}
	if n != 0 {
		if code := wsops.EndSession(c, ctx, n, clienv.ParkGroup); code != 0 {
			return code
		}
	}
	// The harness ends last, so a cleanup that failed above leaves it running.
	if !found {
		fmt.Fprintln(c.Err, "harness not found; exit it by hand")
		return 1
	}
	fmt.Fprintf(c.Out, "resume with: %s\n", harnesskit.ResumeFor(program, mine))
	// A harness walkie does not end itself keeps running until its own exit key, so the
	// message says what closed and that the harness keeps running, and exit reports that
	// automatic exit did not happen.
	if manual, ok := ManualHarnessExit[program]; ok {
		what := "nothing to close"
		if n != 0 {
			what = fmt.Sprintf("session #%d is closed", n)
		}
		fmt.Fprintf(c.Out, "%s; %s keeps running; press %s in its terminal to exit it\n", what, manual.Name, manual.Key)
		return 1
	}
	if err := tree.Kill(pid); err != nil {
		fmt.Fprintln(c.Err, "could not end the harness; exit it by hand")
		return 1
	}
	return 0
}
