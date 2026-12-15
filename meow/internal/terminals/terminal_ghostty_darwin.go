//go:build darwin

package terminals

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/workspaces"
)

// The Ghostty backend keeps one Ghostty window per workspace and gives each agent a new tab in
// it. The command goes in as the tab's first typed line, so the tab keeps the user's login shell
// and stays open when the agent ends. Ghostty with no tab support (non-native fullscreen) gives
// the agent a window of its own instead. A launch never claims the agent is ready.

// ghosttyTimeout is how long one osascript call may run. Ghostty was seen to hang on its first
// calls of a day, and a hung call must not block the daemon.
const ghosttyTimeout = 20 * time.Second

// ghosttyProbeTimeout is how long the check for the app may run. A hung answer counts as no, so
// a start never waits on it.
const ghosttyProbeTimeout = 5 * time.Second

// ghosttyOnThisMac asks macOS for the bundle id of the Ghostty app. That answers without
// starting the app, and fails when the app is not installed.
func ghosttyOnThisMac(run TermRun) bool {
	ctx, cancel := context.WithTimeout(context.Background(), ghosttyProbeTimeout)
	defer cancel()
	out, err := applescript(ctx, run, `id of application "Ghostty"`)
	return err == nil && strings.TrimSpace(out) != ""
}

// ghosttyID matches the ids Ghostty gives windows, tabs and terminals: letters, digits, dashes.
// An id is put inside a script, so nothing else gets through.
var ghosttyID = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// ghosttyTerm is the Ghostty implementation of Backend. timeout is zero in production and
// means ghosttyTimeout; a test sets a short one.
type ghosttyTerm struct {
	run     TermRun
	timeout time.Duration
	// pause waits between two looks at a new tab and says no once the wait is over. It is nil
	// outside tests, and then the real clock is used. A test sets it, so no test waits.
	pause func(ctx context.Context, d time.Duration) bool
}

func init() {
	registerTerminalBackend("ghostty", func(run TermRun) Backend { return &ghosttyTerm{run: run} })
}

// Name is the backend name a record carries.
func (g *ghosttyTerm) Name() string { return "ghostty" }

// script runs one AppleScript with a time limit. A call that runs out of time may still have
// done its work, so it is uncertain and never retried.
func (g *ghosttyTerm) script(ctx context.Context, script string) (string, error) {
	limit := g.timeout
	if limit == 0 {
		limit = ghosttyTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out, err := applescript(callCtx, g.run, script)
	if err != nil && (callCtx.Err() != nil || errors.Is(err, context.DeadlineExceeded)) {
		return "", fmt.Errorf("%w: Ghostty gave no answer in %s", ErrUncertain, limit)
	}
	return out, err
}

// ghosttyError turns the two failures a person can fix into one clear message each, and leaves
// every other failure as it came.
func ghosttyError(err error) error {
	text := err.Error()
	switch {
	case deniedAutomation(err):
		return fmt.Errorf("%w: macOS blocks Ghostty control; allow Automation for this app in System Settings", ErrUnsupported)
	case strings.Contains(text, "(-2740)") || strings.Contains(text, "(-2741)") || strings.Contains(text, "(-1708)"):
		return fmt.Errorf("%w: this Ghostty does not take AppleScript commands; check that macos-applescript is not false in its config", ErrUnsupported)
	}
	return err
}

// ghosttyConfig is the script lines that build one surface configuration: the folder the tab
// starts in and the line typed into its shell, each only when there is one.
func ghosttyConfig(dir, input string) string {
	lines := `set cfg to new surface configuration
`
	if dir != "" {
		lines += `set initial working directory of cfg to "` + applescriptQuote(dir) + `"
`
	}
	if input != "" {
		lines += `set initial input of cfg to "` + applescriptQuote(input) + `" & linefeed
`
	}
	return lines
}

// Ensure keeps the recorded window while Ghostty still has it, and makes a new one when Ghostty
// says it is gone. Any other failure keeps the record, so a busy Ghostty never splits a workspace.
func (g *ghosttyTerm) Ensure(ctx context.Context, place workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	if place.Container != "" {
		if !ghosttyID.MatchString(place.Container) {
			return workspaces.TerminalPlace{}, fmt.Errorf("%w: bad window %q", ErrBadRecord, place.Container)
		}
		out, err := g.script(ctx, fmt.Sprintf(`tell application "Ghostty" to return id of window id "%s"`, applescriptQuote(place.Container)))
		switch {
		case err == nil:
			if strings.TrimSpace(out) != place.Container {
				return workspaces.TerminalPlace{}, fmt.Errorf("%w: Ghostty answered window %q for %s", ErrBadRecord, strings.TrimSpace(out), place.Container)
			}
			return place, nil
		case windowLost(err):
			// Ghostty said the window is gone. Forget it, and the code below makes a new one.
			place.Container = ""
		default:
			return workspaces.TerminalPlace{}, fmt.Errorf("can't reach Ghostty to check window %s: %w", place.Container, ghosttyError(err))
		}
	}
	if place.Root == "" || !filepath.IsAbs(place.Root) {
		return workspaces.TerminalPlace{}, fmt.Errorf("%w: a Ghostty window needs an absolute project folder", ErrBadRecord)
	}
	res, err := g.openWindow(ctx, place.Root, "")
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	place.Container, place.Backend = res.Container, "ghostty"
	return place, nil
}

// Launch types the command into a new tab of the recorded window. A Ghostty that cannot make a
// tab gets the agent a window of its own, and the recorded window stays as it was. A command
// never goes anywhere but the tab or window this call made.
func (g *ghosttyTerm) Launch(ctx context.Context, place workspaces.TerminalPlace, spec LaunchSpec) (LaunchResult, error) {
	if !ghosttyID.MatchString(place.Container) {
		return LaunchResult{}, fmt.Errorf("%w: bad window %q", ErrBadRecord, place.Container)
	}
	if spec.Dir == "" || !filepath.IsAbs(spec.Dir) {
		return LaunchResult{}, fmt.Errorf("%w: a Ghostty tab needs an absolute project folder", ErrBadRecord)
	}
	command := ShellLine([]string{"cd", spec.Dir}) + " && " + ShellLine(LaunchArgv(spec))
	if strings.ContainsAny(command, "\n\r") {
		return LaunchResult{}, fmt.Errorf("%w: a launch argument holds a line break", ErrBadRecord)
	}
	script := `tell application "Ghostty"
` + ghosttyConfig(spec.Dir, command) + fmt.Sprintf(`set tb to new tab in (window id "%s") with configuration cfg
return (id of tb) & "," & (id of focused terminal of tb)
end tell`, applescriptQuote(place.Container))
	out, err := g.script(ctx, script)
	if err != nil {
		switch {
		case errors.Is(err, ErrUncertain):
			return LaunchResult{State: LaunchUncertain, Detail: "a tab may have opened"}, err
		case strings.Contains(err.Error(), "Failed to create tab"):
			// No tab was made, so a window of its own is safe.
			return g.openWindow(ctx, spec.Dir, command)
		}
		return LaunchResult{}, ghosttyError(err)
	}
	fields := strings.Split(strings.TrimSpace(out), ",")
	if len(fields) != 2 || !ghosttyID.MatchString(strings.TrimSpace(fields[0])) || !ghosttyID.MatchString(strings.TrimSpace(fields[1])) {
		return LaunchResult{State: LaunchUncertain, Detail: "Ghostty did not name the new tab"},
			fmt.Errorf("%w: Ghostty did not report the new tab: %q", ErrUncertain, strings.TrimSpace(out))
	}
	// PID stays 0, as in Terminal.app. Ghostty's pid is the process in front at that moment, which
	// is the login shell this early, not the agent, and a caller keeps the pid as proof of the agent.
	return LaunchResult{Container: place.Container, Terminal: strings.TrimSpace(fields[1]), State: LaunchStarted}, nil
}

// openWindow makes a window of its own and finds it by the one terminal id that was not there
// before. In non-native fullscreen the reference new window returns cannot be read, so the ids
// are listed before and after. Anything but exactly one new id claims nothing.
func (g *ghosttyTerm) openWindow(ctx context.Context, dir, input string) (LaunchResult, error) {
	before, err := g.terminalIDs(ctx)
	if err != nil {
		return LaunchResult{}, err
	}
	if _, err := g.script(ctx, `tell application "Ghostty"
`+ghosttyConfig(dir, input)+`new window with configuration cfg
end tell`); err != nil {
		if errors.Is(err, ErrUncertain) {
			return LaunchResult{State: LaunchUncertain, Detail: "a window may have opened"}, err
		}
		return LaunchResult{}, ghosttyError(err)
	}
	unproved := LaunchResult{State: LaunchUncertain, Detail: "a window may have opened"}
	after, err := g.terminalIDs(ctx)
	if err != nil {
		return unproved, fmt.Errorf("%w: cannot list Ghostty terminals after the new window: %v", ErrUncertain, err)
	}
	seen := make(map[string]bool, len(before))
	for _, id := range before {
		seen[id] = true
	}
	var fresh []string
	for _, id := range after {
		if !seen[id] {
			fresh = append(fresh, id)
		}
	}
	if len(fresh) != 1 {
		return unproved, fmt.Errorf("%w: %d new Ghostty terminals after the new window, not one", ErrUncertain, len(fresh))
	}
	unproved.Terminal = fresh[0]
	out, err := g.script(ctx, fmt.Sprintf(`tell application "Ghostty" to return id of (first window whose (id of terminals) contains "%s")`, fresh[0]))
	window := strings.TrimSpace(out)
	if err != nil || !ghosttyID.MatchString(window) {
		return unproved, fmt.Errorf("%w: Ghostty did not name the window of the new terminal", ErrUncertain)
	}
	return LaunchResult{Container: window, Terminal: fresh[0], State: LaunchStarted}, nil
}

// terminalIDs lists every terminal id Ghostty has.
func (g *ghosttyTerm) terminalIDs(ctx context.Context) ([]string, error) {
	ids, err := g.idList(ctx, `tell application "Ghostty" to return id of every terminal`)
	if err != nil {
		return nil, ghosttyError(err)
	}
	return ids, nil
}

// idList runs a script that answers a list of ids. An id that does not look like one is refused.
func (g *ghosttyTerm) idList(ctx context.Context, script string) ([]string, error) {
	out, err := g.script(ctx, script)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(out) == "" {
		return nil, nil
	}
	ids := strings.Split(out, ",")
	for i, id := range ids {
		ids[i] = strings.TrimSpace(id)
		if !ghosttyID.MatchString(ids[i]) {
			return nil, fmt.Errorf("%w: Ghostty gave the terminal id %q", ErrBadRecord, ids[i])
		}
	}
	return ids, nil
}

// checkIDs refuses a window or terminal id that could carry anything into a script.
func checkIDs(window, terminal string) error {
	if !ghosttyID.MatchString(window) || !ghosttyID.MatchString(terminal) {
		return fmt.Errorf("%w: bad window or terminal %q/%q", ErrBadRecord, window, terminal)
	}
	return nil
}

// Ready says whether the recorded terminal is still in the recorded window. A terminal that is
// gone, or sits in another window, is not ready. A window Ghostty says it does not have is gone.
// Anything else is an error, never "not ready": a caller clears a launch record on that answer.
func (g *ghosttyTerm) Ready(ctx context.Context, place workspaces.TerminalPlace, terminal string) (bool, error) {
	if err := checkIDs(place.Container, terminal); err != nil {
		return false, err
	}
	ids, err := g.idList(ctx, fmt.Sprintf(`tell application "Ghostty" to return id of every terminal of window id "%s"`, applescriptQuote(place.Container)))
	if err != nil {
		if windowLost(err) {
			return false, nil
		}
		return false, fmt.Errorf("can't reach Ghostty to check window %s: %w", place.Container, ghosttyError(err))
	}
	for _, id := range ids {
		if id == terminal {
			return true, nil
		}
	}
	return false, nil
}

// ghosttyNoTerminal is the error the stop script raises when the window holds no such terminal.
const ghosttyNoTerminal = "walkie: no such terminal in this window"

// Stop closes the recorded terminal and nothing else, and returns the terminal's pid. A tab can
// hold other splits, the user's own or another session's, and they stay open. Finding the
// terminal in the recorded window, reading the pid and the close are one script, so a click in
// between cannot make it close another terminal. It never looks outside the recorded window.
// Ghostty's pid is the process in front, so walkie cannot check it against want before the close.
func (g *ghosttyTerm) Stop(ctx context.Context, place workspaces.TerminalPlace, terminal string, _ ownership.Record) (int, error) {
	if err := checkIDs(place.Container, terminal); err != nil {
		return 0, err
	}
	window, id := applescriptQuote(place.Container), applescriptQuote(terminal)
	out, err := g.script(ctx, fmt.Sprintf(`tell application "Ghostty"
set found to false
repeat with tb in tabs of window id "%[1]s"
if (id of terminals of tb) contains "%[2]s" then set found to true
end repeat
if not found then error "%[3]s"
set p to pid of terminal id "%[2]s"
close (terminal id "%[2]s")
return p
end tell`, window, id, ghosttyNoTerminal))
	switch {
	case err == nil:
	case windowLost(err) || strings.Contains(err.Error(), ghosttyNoTerminal):
		return 0, fmt.Errorf("%w: Ghostty has no terminal %s in window %s; nothing was closed", ErrBadRecord, terminal, place.Container)
	default:
		return 0, ghosttyError(err)
	}
	pid, convErr := strconv.Atoi(strings.TrimSpace(out))
	if convErr != nil || pid <= 0 {
		return 0, fmt.Errorf("%w: Ghostty closed the terminal but gave no process id: %q", ErrUncertain, strings.TrimSpace(out))
	}
	return pid, nil
}

// ghosttyPane fills a Ghostty record from the harness's tty: the terminal that has that tty and
// the window that holds it. The lookup only reads and never looks at the front window. A tty
// that cannot be read, no answer, or an answer that is not two ids leaves the record as it
// came, so a record never names a terminal walkie did not find.
func ghosttyPane(ctx context.Context, run TermRun, rec PaneRecord, pid int) PaneRecord {
	out, err := run(ctx, []string{"ps", "-o", "tty=", "-p", strconv.Itoa(pid)}, "")
	tty := "/dev/" + strings.TrimSpace(out)
	if err != nil || !validTTY(tty) || strings.TrimSpace(out) == "" || strings.Contains(out, "?") {
		return rec
	}
	out, err = applescript(ctx, run, fmt.Sprintf(`tell application "Ghostty"
repeat with w in windows
repeat with t in terminals of w
if (tty of t) is "%s" then return (id of t) & "," & (id of w)
end repeat
end repeat
return ""
end tell`, applescriptQuote(tty)))
	fields := strings.Split(strings.TrimSpace(out), ",")
	if err != nil || len(fields) != 2 || checkIDs(fields[1], fields[0]) != nil {
		return rec
	}
	rec.Backend, rec.Pane, rec.Window = "ghostty", fields[0], fields[1]
	return rec
}

// ghosttyPanePID is the process in front in the terminal with that id. A terminal that is gone,
// an id that is not one, or no answer in time gives none.
func ghosttyPanePID(ctx context.Context, run TermRun, id string) (int, bool) {
	if !ghosttyID.MatchString(id) {
		return 0, false
	}
	ctx, cancel := context.WithTimeout(ctx, ghosttyProbeTimeout)
	defer cancel()
	out, err := applescript(ctx, run, fmt.Sprintf(`tell application "Ghostty" to return pid of terminal id "%s"`, id))
	pid, convErr := strconv.Atoi(strings.TrimSpace(out))
	if err != nil || convErr != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

// RenameTab names the one tab of the recorded window that holds the recorded terminal. A tab
// that also holds the terminal of another session is shared, so it keeps the name it has.
// Finding the tab and naming it are one script, so the name cannot land on another tab.
func (g *ghosttyTerm) RenameTab(ctx context.Context, pane PaneRecord, name string, others []PaneRecord) error {
	if checkIDs(pane.Window, pane.Pane) != nil || strings.ContainsAny(name, "\n\r") {
		return fmt.Errorf("%w: Ghostty needs the terminal's id, its window and a name on one line", ErrUnsupported)
	}
	var shared []string
	for _, o := range others {
		if o.Backend == "ghostty" && o.Pane != pane.Pane && ghosttyID.MatchString(o.Pane) {
			shared = append(shared, `"`+o.Pane+`"`)
		}
	}
	_, err := g.script(ctx, fmt.Sprintf(`tell application "Ghostty"
repeat with tb in tabs of window id "%[1]s"
set ids to id of terminals of tb
if ids contains "%[2]s" then
repeat with o in {%[3]s}
if ids contains (contents of o) then return "shared"
end repeat
set tabId to id of tb
set name override of (tab id tabId of window id "%[1]s") to "%[4]s"
return "named"
end if
end repeat
error "%[5]s"
end tell`, pane.Window, pane.Pane, strings.Join(shared, ", "), applescriptQuote(name), ghosttyNoTerminal))
	switch {
	case err == nil:
		return nil
	case windowLost(err) || strings.Contains(err.Error(), ghosttyNoTerminal):
		return fmt.Errorf("%w: Ghostty has no terminal %s in window %s; nothing was named", ErrBadRecord, pane.Pane, pane.Window)
	}
	return ghosttyError(err)
}

// ghosttyAgentWait is how long a new tab gets to start its agent. The tab's shell reads its
// profile first, so the process in front is a shell for a moment. ghosttyAgentPoll is the gap
// between two looks.
const (
	ghosttyAgentWait = 20 * time.Second
	ghosttyAgentPoll = 250 * time.Millisecond
)

// wait pauses between two looks at a new tab and says no once the wait is over.
func (g *ghosttyTerm) wait(ctx context.Context, d time.Duration) bool {
	if g.pause != nil {
		return g.pause(ctx, d)
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// LaunchedPID waits for the agent to show in front of the tab a launch made, and only ever
// reads that one terminal's pid. It answers 0 when the wait ends first, when Ghostty no longer
// has the terminal, or when Ghostty does not answer.
func (g *ghosttyTerm) LaunchedPID(ctx context.Context, res LaunchResult, programs []string) int {
	// The caller's time limit is for one quick call. This wait keeps its own full time.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ghosttyAgentWait)
	defer cancel()
	for {
		pid, ok := ghosttyPanePID(ctx, g.run, res.Terminal)
		if !ok {
			return 0
		}
		// A pid the process table does not hold proves nothing, so the look goes on.
		if _, command, known := ownership.Tree().Look(pid); known && slices.Contains(programs, platform.ProgramOf(command)) {
			return pid
		}
		if !g.wait(ctx, ghosttyAgentPoll) {
			return 0
		}
	}
}

// GhosttyAttach opens a Ghostty tab that runs argv and brings Ghostty to the front, so the user
// sees it. The tab goes in the window in front, and a Ghostty with no window gets one.
func GhosttyAttach(ctx context.Context, run TermRun, argv []string) error {
	command := ShellLine(argv)
	if strings.ContainsAny(command, "\n\r") {
		return fmt.Errorf("%w: an argument holds a line break", ErrBadRecord)
	}
	g := &ghosttyTerm{run: run}
	_, err := g.script(ctx, `tell application "Ghostty"
activate
`+ghosttyConfig("", command)+`if (count of windows) > 0 then
new tab in front window with configuration cfg
else
new window with configuration cfg
end if
end tell`)
	if err != nil {
		return ghosttyError(err)
	}
	return nil
}
