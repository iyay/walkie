package app

import (
	"context"
	"fmt"

	"walkie/internal/terminals"
)

// openAttach shows the new agent: in Rex, Terminal.app or Ghostty it opens a tab that runs tmux
// attach on target. For any other terminal, or a tab that does not open, it returns that command
// for the user to run by hand.
func openAttach(ctx context.Context, run terminals.TermRun, termProgram string, rex terminals.RexServer, socket, target string) (string, error) {
	argv := attachArgv(socket, target)
	var err error
	switch termProgram {
	case "rex":
		err = terminals.RexAttach(ctx, run, rex, argv)
	case "Apple_Terminal":
		err = terminals.Attach(ctx, run, argv)
	case "ghostty":
		err = terminals.GhosttyAttach(ctx, run, argv)
	default:
		err = fmt.Errorf("%w: walkie cannot open a tab in %q", terminals.ErrUnsupported, termProgram)
	}
	if err != nil {
		return attachLine(socket, target), err
	}
	return "", nil
}

// attachArgv is the command that shows one tmux session, on its own socket when the workspace
// recorded one.
func attachArgv(socket, target string) []string {
	// -u keeps the screen right when the tab opens with no locale.
	argv := []string{"tmux", "-u"}
	if socket != "" {
		argv = append(argv, "-S", socket)
	}
	return append(argv, "attach", "-t", target)
}

// attachLine is the same command as one line the user can run by hand.
func attachLine(socket, target string) string {
	line := "tmux "
	if socket != "" {
		line += "-S " + terminals.ShellLine([]string{socket}) + " "
	}
	return line + "attach -t " + terminals.ShellLine([]string{target})
}
