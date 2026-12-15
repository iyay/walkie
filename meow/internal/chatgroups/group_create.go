package chatgroups

import (
	"fmt"
	"strconv"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/wire"
)

// GroupCreate runs the group creation commands: status, or resolve.
func GroupCreate(c *clienv.Env, args []string) int {
	usage := func() int {
		fmt.Fprint(c.Err, "usage: walkie group-create status | walkie group-create resolve <attempt> --group <jid>|--not-created\n")
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	switch args[0] {
	case "status":
		if len(args) != 1 {
			return usage()
		}
		resp, why := c.AskText(wire.Request{Cmd: "groupcreate", Text: "status"})
		if !resp.OK {
			fmt.Fprintf(c.Err, "walkie group-create: %s\n", why)
			return 1
		}
		PrintCreationStatus(c, resp)
		return 0
	case "resolve":
		if len(args) < 3 {
			return usage()
		}
		attempt, group, notCreated := args[1], "", false
		for i := 2; i < len(args); i++ {
			switch {
			case args[i] == "--not-created":
				notCreated = true
			case args[i] == "--group" && i+1 < len(args):
				i++
				group = args[i]
			default:
				return usage()
			}
		}
		if !notCreated && group == "" {
			return usage()
		}
		r := wire.Request{Cmd: "groupcreate", Text: "resolve", To: attempt}
		if notCreated {
			r.Parts = map[string]string{"not_created": "1"}
		} else {
			r.Name = group
		}
		resp, why := c.AskText(r)
		if !resp.OK {
			fmt.Fprintf(c.Err, "walkie group-create: %s\n", why)
			return 1
		}
		if notCreated {
			fmt.Fprintf(c.Out, "attempt %s: recorded as not created; retrying may create a duplicate group\n", attempt)
			return 0
		}
		fmt.Fprintf(c.Out, "attempt %s: %s %s\n", attempt, resp.ID, resp.Status)
		return 0
	}
	return usage()
}

// PrintCreationStatus says what the guard holds, and never starts a create.
func PrintCreationStatus(c *clienv.Env, resp daemonapi.Response) {
	if blocked, _ := CreationBlocked(resp); blocked {
		// An older daemon sends no step, so a step that is missing or makes no sense is left
		// out and the deadline prints alone.
		step := ""
		if n, err := strconv.Atoi(resp.Parts["step"]); err == nil && n > 0 && n < 1000 {
			step = fmt.Sprintf(" (step %d)", n)
		}
		// walkie's own budget holds the create, not WhatsApp, so it says limited, with no step.
		state := "blocked"
		if resp.Parts["limit"] == "budget" {
			state, step = "limited", ""
		}
		if until, err := time.Parse(time.RFC3339, resp.Status); err == nil {
			// The daemon writes UTC. The person reads the clock on the wall, as in the
			// Announcement notice, so the time prints in local time.
			fmt.Fprintf(c.Out, "group creation: %s until %s (%s left)%s\n", state, until.Local(), time.Until(until).Round(time.Minute), step)
		} else {
			fmt.Fprintf(c.Out, "group creation: %s until %s%s\n", state, resp.Status, step)
		}
	} else if resp.Parts["count_unreadable"] != "" {
		// A broken count refuses every create, so the status must not read as free.
		fmt.Fprintln(c.Out, "group creation: limited while the create count cannot be read")
	} else {
		fmt.Fprintln(c.Out, "group creation: not blocked")
	}
	if line := budgetLine(resp.Parts); line != "" {
		fmt.Fprintln(c.Out, line)
	}
	if resp.ID == "" {
		fmt.Fprintln(c.Out, "unresolved attempt: none")
		return
	}
	fmt.Fprintf(c.Out, "unresolved attempt: %s (%s %q, phase %s)\n", resp.ID, resp.Parts["operation"], resp.Parts["name"], resp.Parts["phase"])
	if g := resp.Parts["group"]; g != "" {
		fmt.Fprintf(c.Out, "  it returned group %s\n", g)
	}
	if d := resp.Parts["detail"]; d != "" {
		fmt.Fprintf(c.Out, "  %s\n", d)
	}
	fmt.Fprintf(c.Out, "resolve it with: walkie group-create resolve %s --group <jid>|--not-created\n", resp.ID)
}

// budgetLine is the create budget as the daemon counts it. An older daemon sends no counts,
// and a count that makes no sense is not shown, so either gives no line at all.
func budgetLine(parts map[string]string) string {
	if path := parts["count_unreadable"]; path != "" {
		return "create budget: cannot read " + path
	}
	var n [4]int
	for i, key := range []string{"hour_creates", "hour_limit", "day_creates", "day_limit"} {
		v, err := strconv.Atoi(parts[key])
		if err != nil || v < 0 {
			return ""
		}
		n[i] = v
	}
	return fmt.Sprintf("create budget: %d of %d this hour, %d of %d today", n[0], n[1], n[2], n[3])
}
