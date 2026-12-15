package lifecycle

import (
	"context"
	"fmt"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/wsops"
)

// agentStopCommand is the user's explicit stop: walkie agent stop <n>.
func agentStopCommand(c *clienv.Env, ctx context.Context, args []string) int {
	if len(args) >= 1 && args[0] == "--launch" {
		if len(args) != 3 {
			fmt.Fprint(c.Err, "usage: walkie agent stop <n>\n       walkie agent stop --launch <workspace> <token>\n")
			return 2
		}
		if scope := harnessrt.CallerScope(c); scope.Scoped() && !scope.Workspaces[args[1]] {
			fmt.Fprintf(c.Err, "walkie agent stop: workspace %s is not %s; nothing stopped.\n", clienv.WorkspaceLabel(c, args[1]), scope.Label(c))
			return 1
		}
		resp, why := c.AskText(wire.Request{Cmd: "agentstop", Parts: map[string]string{"workspace": args[1], "launch": args[2]}})
		if !resp.OK {
			fmt.Fprintf(c.Err, "walkie agent stop: %s\n", why)
			return 1
		}
		fmt.Fprintf(c.Out, "%s %s\n", resp.Status, resp.ID)
		return 0
	}
	if len(args) != 1 {
		fmt.Fprint(c.Err, "usage: walkie agent stop <n>\n       walkie agent stop --launch <workspace> <token>\n")
		return 2
	}
	n, ok := statedir.ParseSession(args[0])
	if !ok {
		fmt.Fprint(c.Err, "walkie agent stop: the session is a number\n")
		return 2
	}
	// The daemon checks the session is a managed agent; the caller's own workspace is checked
	// here, where the caller's identity is known.
	if line := harnessrt.CallerScope(c).Refusal(c, n); line != "" && c.SessionExists(n) {
		fmt.Fprintln(c.Err, line)
		return 1
	}
	resp, why := c.AskText(wire.Request{Cmd: "agentstop", Parts: map[string]string{"session": args[0]}})
	if !resp.OK {
		fmt.Fprintf(c.Err, "walkie agent stop: %s\n", why)
		return 1
	}
	fmt.Fprintf(c.Out, "%s %s\n", resp.Status, resp.ID)
	return 0
}

// AgentCommand runs the managed-agent operations, separate from the channel-only walkie stop.
func AgentCommand(c *clienv.Env, ctx context.Context, args []string) int {
	if len(args) < 1 {
		fmt.Fprint(c.Err, "usage: walkie agent start <n> [harness]\n       walkie agent stop <n>\n       walkie agent stop --launch <workspace> <token>\n")
		return 2
	}
	switch args[0] {
	case "start":
		return wsops.AgentStartCommand(c, ctx, args[1:])
	case "stop":
		return agentStopCommand(c, ctx, args[1:])
	}
	fmt.Fprint(c.Err, "usage: walkie agent start <n> [harness]\n       walkie agent stop <n>\n       walkie agent stop --launch <workspace> <token>\n")
	return 2
}
