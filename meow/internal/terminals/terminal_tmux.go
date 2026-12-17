package terminals

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"walkie/internal/ownership"
	"walkie/internal/workspaces"
)

// The tmux backend keeps one dedicated session per workspace and starts each agent in its own
// window inside that session. Every call names the session explicitly, so nothing depends on
// which tmux client or window is current, and a rejected or unclear answer is reported rather
// than retried against another session.

// tmuxTerm is the tmux implementation of Backend.
type tmuxTerm struct {
	run TermRun
}

func init() {
	registerTerminalBackend("tmux", func(run TermRun) Backend { return &tmuxTerm{run: run} })
}

// Name is the backend name a record carries.
func (t *tmuxTerm) Name() string { return "tmux" }

// tmuxSessionLabel is the recorded session name: short, and free of the characters tmux
// refuses in a session name.
func tmuxSessionLabel(workspaceID string) string {
	return "walkie-" + strings.TrimPrefix(workspaceID, "ws_")
}

// TmuxResult runs one tmux command and returns its standard output. A recorded socket names the
// server the workspace was made on: tmux uses the default one otherwise.
func TmuxResult(ctx context.Context, run TermRun, socket, dir string, argv ...string) (string, error) {
	name := argv[0]
	if socket != "" {
		argv = append([]string{"-S", socket}, argv...)
	}
	// The daemon runs with no locale. -u makes tmux keep tabs and glyphs in what it prints, so
	// pane lists and screens read the same as in the user's own shell.
	out, err := run(ctx, append([]string{"tmux", "-u"}, argv...), dir)
	if err != nil {
		return "", fmt.Errorf("tmux %s: %v", name, err)
	}
	return out, nil
}

// sessionLost says whether tmux answered that the session, or the whole server, is gone. After a
// reboot the socket file is gone too, and tmux says so as "error connecting to ... (No such file
// or directory)". Any other failure is no proof, and a second session next to a live one would
// split the workspace.
func sessionLost(err error) bool {
	text := err.Error()
	return strings.Contains(text, "can't find session") || strings.Contains(text, "no server running") ||
		(strings.Contains(text, "error connecting to") && strings.Contains(text, "No such file or directory"))
}

// Ensure makes the workspace's dedicated session or reuses the recorded one.
func (t *tmuxTerm) Ensure(ctx context.Context, place workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	if place.Container != "" {
		_, err := TmuxResult(ctx, t.run, place.Socket, "", "has-session", "-t", place.Container)
		if err == nil {
			// An older record kept no socket; it heals here.
			if place.Socket == "" {
				place.Socket = tmuxSocketPath(ctx, t.run, "", place.Container)
			}
			return place, nil
		}
		if !sessionLost(err) {
			return workspaces.TerminalPlace{}, fmt.Errorf("%w: tmux could not check session %q: %v", ErrBadRecord, place.Container, err)
		}
		// tmux said the session is gone. Forget it, and the code below makes a new one.
		place.Container = ""
	}
	if place.Root == "" || !filepath.IsAbs(place.Root) {
		return workspaces.TerminalPlace{}, fmt.Errorf("%w: a tmux session needs an absolute project folder", ErrBadRecord)
	}
	name := tmuxSessionLabel(place.Workspace)
	// -d keeps the launch in the background; -c and -n place it without touching the user's
	// tmux settings, and nothing attaches or focuses.
	newSession := []string{"new-session", "-d", "-s", name, "-c", place.Root, "-n", "walkie"}
	if place.Socket != "" {
		if _, err := os.Stat(filepath.Dir(place.Socket)); os.IsNotExist(err) {
			// A restart empties the tmp folder, and tmux makes no folder for a path given with
			// -S. tmux makes its own folder, safely, only for a name in this user's folder.
			label, ok := defaultTmuxSocket(place.Socket)
			if !ok {
				return workspaces.TerminalPlace{}, fmt.Errorf("%w: the folder %s of the tmux socket is gone, and walkie does not make it; start tmux there yourself, or run walkie workspace backend tmux inside tmux", ErrBadRecord, filepath.Dir(place.Socket))
			}
			return t.ensureByLabel(ctx, place, label, newSession)
		}
	}
	if _, err := TmuxResult(ctx, t.run, place.Socket, "", newSession...); err != nil {
		return workspaces.TerminalPlace{}, err
	}
	place.Container = name
	place.Backend = "tmux"
	// Keep the socket the session was made on. A daemon later started without that environment
	// would otherwise look for the session on the default server and make a second one.
	place.Socket = tmuxSocketPath(ctx, t.run, place.Socket, name)
	return place, nil
}

// ensureByLabel starts the workspace session on the server tmux names label, and records the
// socket that server reports. A server that cannot say keeps the old path: it is the same one.
func (t *tmuxTerm) ensureByLabel(ctx context.Context, place workspaces.TerminalPlace, label string, newSession []string) (workspaces.TerminalPlace, error) {
	byLabel := func(argv ...string) (string, error) {
		out, err := t.run(ctx, append([]string{"tmux", "-u", "-L", label}, argv...), "")
		if err != nil {
			return "", fmt.Errorf("tmux %s: %v", argv[0], err)
		}
		return out, nil
	}
	if _, err := byLabel(newSession...); err != nil {
		return workspaces.TerminalPlace{}, err
	}
	place.Container = newSession[3]
	place.Backend = "tmux"
	out, err := byLabel("display-message", "-p", "-t", place.Container, "#{socket_path}")
	if path := strings.TrimSpace(out); err == nil && filepath.IsAbs(path) {
		place.Socket = path
	}
	return place, nil
}

// defaultTmuxSocket says whether socket sits right in this user's own tmux folder, the one
// tmux -L uses: tmux-<uid> under TMUX_TMPDIR, or /tmp. It gives the server name. A path that
// climbs with "..", sits deeper, or belongs to another user is not that folder. The tmp folder
// may be a link, like /tmp on macOS, so both spellings count.
func defaultTmuxSocket(socket string) (string, bool) {
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket {
		return "", false
	}
	base := os.Getenv("TMUX_TMPDIR")
	if base == "" {
		base = "/tmp"
	}
	folder := "tmux-" + strconv.Itoa(os.Getuid())
	label := filepath.Base(socket)
	parent := filepath.Dir(filepath.Dir(socket))
	if filepath.Base(filepath.Dir(socket)) != folder || label == "." || label == ".." {
		return "", false
	}
	if parent == filepath.Clean(base) {
		return label, true
	}
	real, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", false
	}
	if recorded, err := filepath.EvalSymlinks(parent); err == nil && recorded == real {
		return label, true
	}
	return "", false
}

// tmuxSocketPath asks the server a session lives on for its socket. Best effort: an older tmux,
// or a server that cannot answer, leaves the record as it was.
func tmuxSocketPath(ctx context.Context, run TermRun, socket, session string) string {
	out, err := TmuxResult(ctx, run, socket, "", "display-message", "-p", "-t", session, "#{socket_path}")
	if path := strings.TrimSpace(out); err == nil && filepath.IsAbs(path) {
		return path
	}
	// A record that has a socket keeps it: losing it would fall back to the default server.
	return socket
}

// Launch starts one window in the recorded session and returns its pane id.
func (t *tmuxTerm) Launch(ctx context.Context, place workspaces.TerminalPlace, spec LaunchSpec) (LaunchResult, error) {
	out, err := TmuxResult(ctx, t.run, place.Socket, "", "new-window", "-d", "-P", "-F", "#{pane_id}", "-t", place.Container, "-n", spec.Label, "-c", spec.Dir, ShellLine(LaunchArgv(spec)))
	if err != nil {
		return LaunchResult{}, err
	}
	pane := strings.TrimSpace(out)
	if pane == "" {
		return LaunchResult{}, fmt.Errorf("%w: tmux created no pane", ErrUncertain)
	}
	res := LaunchResult{Container: place.Container, Terminal: pane, State: LaunchStarted}
	if pid, ok := t.pid(ctx, place.Socket, place.Container, pane, spec.Argv); ok {
		res.PID = pid
	}
	return res, nil
}

// TmuxPanes reads the session's panes: their ids, pids and the command each runs. With no
// session it reads every pane on the server, since a pane id is unique there.
func TmuxPanes(ctx context.Context, run TermRun, socket, session string) (map[string]string, error) {
	// -s reads every window of the session: without it tmux lists only the current window.
	args := []string{"list-panes", "-s", "-t", session}
	if session == "" {
		args = []string{"list-panes", "-a"}
	}
	out, err := TmuxResult(ctx, run, socket, "", append(args, "-F", "#{pane_id}\t#{pane_pid}\t#{pane_current_command}")...)
	if err != nil {
		return nil, err
	}
	panes := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) == 3 {
			panes[fields[0]] = fields[1] + "\t" + fields[2]
		}
	}
	return panes, nil
}

// pid is the pane's pid once tmux reports the launched command as what the pane runs.
func (t *tmuxTerm) pid(ctx context.Context, socket, session, pane string, want []string) (int, bool) {
	panes, err := TmuxPanes(ctx, t.run, socket, session)
	if err != nil || len(want) == 0 {
		return 0, false
	}
	info, ok := panes[pane]
	if !ok {
		return 0, false
	}
	parts := strings.Split(info, "\t")
	// The pane's first process becomes the agent, since the shell and env hand over to it in the
	// same process. So its pid is the agent's, even while tmux still names the shell, and even
	// when a node-based harness is named node.
	if len(parts) != 2 {
		return 0, false
	}
	var pid int
	fmt.Sscanf(parts[0], "%d", &pid)
	return pid, pid > 0
}

// RenameTab gives the recorded pane the name as its title, then names the window that holds it.
// tmux shows the window name in its status line, and renaming it also stops tmux from renaming it
// again by itself. A window another walkie session also has a pane in keeps its name, so one
// session never takes the tab another one lives in.
func (t *tmuxTerm) RenameTab(ctx context.Context, pane PaneRecord, name string, others []PaneRecord) error {
	if _, err := TmuxResult(ctx, t.run, pane.Socket, "", "select-pane", "-t", pane.Pane, "-T", name); err != nil {
		return err
	}
	// Without -s, list-panes reads only the window that holds the pane.
	out, err := TmuxResult(ctx, t.run, pane.Socket, "", "list-panes", "-t", pane.Pane, "-F", "#{pane_id}")
	if err != nil {
		return err
	}
	for _, id := range strings.Fields(out) {
		if id != pane.Pane && slices.ContainsFunc(others, func(o PaneRecord) bool {
			return o.Backend == "tmux" && o.Pane == id && o.Socket == pane.Socket
		}) {
			return nil
		}
	}
	_, err = TmuxResult(ctx, t.run, pane.Socket, "", "rename-window", "-t", pane.Pane, "--", name)
	return err
}

// Stop ends the one recorded pane, and only when the session still holds it.
func (t *tmuxTerm) Stop(ctx context.Context, place workspaces.TerminalPlace, terminal string, want ownership.Record) (int, error) {
	panes, err := TmuxPanes(ctx, t.run, place.Socket, place.Container)
	if err != nil {
		return 0, err
	}
	info, ok := panes[terminal]
	if !ok {
		return 0, fmt.Errorf("%w: tmux no longer has pane %s", ErrBadRecord, terminal)
	}
	pid := 0
	fmt.Sscanf(strings.Split(info, "\t")[0], "%d", &pid)
	// The pane may now hold the user's own work, so it closes only while it runs our launch.
	if err := ownsPane(want, []int{pid}); err != nil {
		return 0, err
	}
	if _, err := TmuxResult(ctx, t.run, place.Socket, "", "kill-pane", "-t", terminal); err != nil {
		return 0, err
	}
	return pid, StoppedProcess(ctx, want)
}

// Ready says whether the pane still runs the launched command. A pane back at its shell has no
// agent in it.
func (t *tmuxTerm) Ready(ctx context.Context, place workspaces.TerminalPlace, terminal string) (bool, error) {
	panes, err := TmuxPanes(ctx, t.run, place.Socket, place.Container)
	if err != nil {
		return false, err
	}
	info, ok := panes[terminal]
	if !ok {
		return false, nil
	}
	parts := strings.Split(info, "\t")
	if len(parts) != 2 {
		return false, nil
	}
	switch parts[1] {
	case "sh", "bash", "zsh", "fish", "tmux":
		return false, nil
	}
	return parts[1] != "", nil
}

// tmuxType types literal text into a pane, then Enter. -l keeps tmux from reading the text as
// key names, and -- keeps text that starts with - from being read as a flag.
func tmuxType(ctx context.Context, run TermRun, socket, pane, text string) error {
	if _, err := TmuxResult(ctx, run, socket, "", "send-keys", "-t", pane, "-l", "--", text); err != nil {
		return err
	}
	_, err := TmuxResult(ctx, run, socket, "", "send-keys", "-t", pane, "Enter")
	return err
}
