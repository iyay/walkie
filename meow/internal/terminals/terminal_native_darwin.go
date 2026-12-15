//go:build darwin

package terminals

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"walkie/internal/ownership"
	"walkie/internal/workspaces"
)

// The macOS backend keeps one Terminal.app window per workspace. Checks and stops name the
// recorded window id and nothing is ever closed. A launch needs that window in front for one
// Cmd+T, and falls back to a window of its own: an answer that does not prove the command ran
// in a tab nobody was using is reported as uncertain.
//
// Terminal's scripting cannot promise background launches: opening its first window activates
// the app. The adapter says that in its record and never claims an unverified placement.

// nativeTerm is the Terminal.app implementation of Backend.
type nativeTerm struct {
	run TermRun
}

func init() {
	registerTerminalBackend("terminal", func(run TermRun) Backend { return &nativeTerm{run: run} })
}

// Name is the backend name a record carries.
func (n *nativeTerm) Name() string { return "terminal" }

// applescript runs one script and returns its output.
func applescript(ctx context.Context, run TermRun, script string) (string, error) {
	return run(ctx, []string{"osascript", "-e", script}, "")
}

// windowLost says whether Terminal answered that the window does not exist (error -1728). Any
// other failure is no proof, and a second window next to a live one would split the workspace.
func windowLost(err error) bool {
	return strings.Contains(err.Error(), "(-1728)")
}

// Ensure makes the workspace's window or verifies the recorded one still exists.
func (n *nativeTerm) Ensure(ctx context.Context, place workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	if place.Container != "" {
		id, err := strconv.Atoi(place.Container)
		if err != nil || id <= 0 {
			return workspaces.TerminalPlace{}, fmt.Errorf("%w: bad window %q", ErrBadRecord, place.Container)
		}
		out, err := applescript(ctx, n.run, fmt.Sprintf(`tell application "Terminal" to return id of window id %d`, id))
		switch {
		case err == nil:
			if strings.TrimSpace(out) != place.Container {
				return workspaces.TerminalPlace{}, fmt.Errorf("%w: Terminal answered window %q for %d", ErrBadRecord, strings.TrimSpace(out), id)
			}
			return place, nil
		case windowLost(err):
			// Terminal said the window is gone. Forget it, and the code below makes a new one.
			place.Container = ""
		default:
			return workspaces.TerminalPlace{}, fmt.Errorf("%w: Terminal has no window %d (%v)", ErrBadRecord, id, err)
		}
	}
	if place.Root == "" || !filepath.IsAbs(place.Root) {
		return workspaces.TerminalPlace{}, fmt.Errorf("%w: a Terminal window needs an absolute project folder", ErrBadRecord)
	}
	// do script with no window is the one documented way to get a fresh window of our own.
	// The shell line is quoted for the shell as well: the folder keeps its spaces when the tab
	// runs it.
	script := fmt.Sprintf(`tell application "Terminal"
do script "%s"
return id of window 1
end tell`, applescriptQuote(ShellLine([]string{"cd", place.Root})))
	out, err := applescript(ctx, n.run, script)
	if err != nil {
		return workspaces.TerminalPlace{}, terminalAppError(err)
	}
	id := strings.TrimSpace(out)
	if _, convErr := strconv.Atoi(id); convErr != nil || id == "" {
		return workspaces.TerminalPlace{}, fmt.Errorf("%w: Terminal returned no window id", ErrUncertain)
	}
	place.Container = id
	place.Backend = "terminal"
	return place, nil
}

// Launch gives the agent a tab or a window nobody was using, and types the literal command only
// there. First it asks the recorded window for a new tab with Cmd+T and reads the tab count back.
// Exactly one more tab means the selected tab is ours, so the command runs in that tab. No new
// tab, or no permission to send keys, opens a new window instead. An answer that proves neither
// is uncertain: nothing runs in a tab that was already there, and nothing is closed to hide it.
func (n *nativeTerm) Launch(ctx context.Context, place workspaces.TerminalPlace, spec LaunchSpec) (LaunchResult, error) {
	if _, err := strconv.Atoi(place.Container); err != nil {
		return LaunchResult{}, fmt.Errorf("%w: bad window %q", ErrBadRecord, place.Container)
	}
	if spec.Dir == "" || !filepath.IsAbs(spec.Dir) {
		return LaunchResult{}, fmt.Errorf("%w: a Terminal tab needs an absolute project folder", ErrBadRecord)
	}
	command := ShellLine([]string{"cd", spec.Dir}) + " && " + ShellLine(LaunchArgv(spec))
	if strings.ContainsAny(command, "\n\r") {
		return LaunchResult{}, fmt.Errorf("%w: a launch argument holds a line break", ErrBadRecord)
	}
	// Cmd+T opens a tab in whichever app is in front, so the script stops unless Terminal is. A
	// slow Mac needs time for the window to come forward and for the new tab to appear, so each
	// step waits up to 2 seconds for it, checking every 0.1 seconds. A wait that runs out gives
	// the same answer as before: Terminal not in front, or no new tab.
	keys := fmt.Sprintf(`tell application "Terminal"
set w to window id %s
set tabCountBefore to count of tabs of w
set index of w to 1
activate
end tell
tell application "System Events"
repeat 20 times
if (name of first application process whose frontmost is true) is "Terminal" then exit repeat
delay 0.1
end repeat
if (name of first application process whose frontmost is true) is not "Terminal" then error "Terminal did not come to the front"
keystroke "t" using command down
end tell
tell application "Terminal"
set w to window id %s
repeat 20 times
if (count of tabs of w) > tabCountBefore then exit repeat
delay 0.1
end repeat
return (tabCountBefore as text) & "," & ((count of tabs of w) as text) & "," & (id of front window as text) & "," & (tty of selected tab of w)
end tell`, place.Container, place.Container)
	out, err := applescript(ctx, n.run, keys)
	if err != nil {
		if tabRefused(err) {
			return n.launchInNewWindow(ctx, command)
		}
		return LaunchResult{}, terminalAppError(err)
	}
	before, after, front, tab, ok := splitTabAnswer(out)
	switch {
	case !ok || !validTTY(tab):
		return LaunchResult{}, fmt.Errorf("%w: Terminal did not report the new tab", ErrUncertain)
	case after == before:
		// Cmd+T made no tab. A new window is the only place left that nobody is using.
		return n.launchInNewWindow(ctx, command)
	case after != before+1:
		return LaunchResult{}, fmt.Errorf("%w: the window went from %d to %d tabs, not one more", ErrUncertain, before, after)
	case front != place.Container:
		// The tab may have landed in another window: a person must look. Nothing ran yet.
		return LaunchResult{Container: place.Container, State: LaunchUncertain, Detail: "the tab may have landed in another window"},
			fmt.Errorf("%w: the front window is %s, not %s", ErrUncertain, front, place.Container)
	}
	// The script checks the selected tab is still the one just proved, so a click in between
	// cannot send the command into a tab that was already in use.
	run := fmt.Sprintf(`tell application "Terminal"
set t to selected tab of window id %s
if (tty of t) is not "%s" then error "the selected tab changed"
set made to do script "%s" in t
return tty of made
end tell`, place.Container, tab, applescriptQuote(command))
	out, err = applescript(ctx, n.run, run)
	if err != nil {
		return LaunchResult{}, terminalAppError(err)
	}
	if strings.TrimSpace(out) != tab {
		return LaunchResult{Container: place.Container, Terminal: tab, State: LaunchUncertain, Detail: "the command may have run in another tab"},
			fmt.Errorf("%w: the command ran in %q, not the new tab %s", ErrUncertain, strings.TrimSpace(out), tab)
	}
	return LaunchResult{Container: place.Container, Terminal: tab, State: LaunchStarted}, nil
}

// launchInNewWindow runs the command in a window of its own. do script with no target always
// makes one, and that window is the agent's place: the workspace's recorded window stays as it
// was. The tab of the new window must be the one the command ran in, or the answer is uncertain.
func (n *nativeTerm) launchInNewWindow(ctx context.Context, command string) (LaunchResult, error) {
	script := fmt.Sprintf(`tell application "Terminal"
set made to do script "%s"
return (id of window 1 as text) & "," & (tty of made) & "," & (tty of selected tab of window 1)
end tell`, applescriptQuote(command))
	out, err := applescript(ctx, n.run, script)
	if err != nil {
		return LaunchResult{}, terminalAppError(err)
	}
	fields := strings.Split(strings.TrimSpace(out), ",")
	if len(fields) != 3 {
		return LaunchResult{}, fmt.Errorf("%w: Terminal did not report the new window", ErrUncertain)
	}
	window, tab, selected := strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1]), strings.TrimSpace(fields[2])
	if id, convErr := strconv.Atoi(window); convErr != nil || id <= 0 || !validTTY(tab) {
		return LaunchResult{}, fmt.Errorf("%w: Terminal did not name the new window and tab", ErrUncertain)
	}
	res := LaunchResult{Container: window, Terminal: tab, State: LaunchStarted}
	if selected != tab {
		res.State = LaunchUncertain
		res.Detail = "the new window may not hold the command"
		return res, fmt.Errorf("%w: the new window %s shows tab %s, not %s", ErrUncertain, window, selected, tab)
	}
	return res, nil
}

// tabRefused says whether the Cmd+T step could not send the key: macOS refused System Events,
// or Terminal never came to the front. Both mean no tab was made, so a new window is safe.
func tabRefused(err error) bool {
	text := err.Error()
	return strings.Contains(text, "(1002)") || strings.Contains(text, "-1743") ||
		strings.Contains(strings.ToLower(text), "not allowed to send keystrokes") ||
		strings.Contains(strings.ToLower(text), "not authorized") ||
		strings.Contains(text, "did not come to the front")
}

// validTTY says whether Terminal gave a device path that is safe inside a quoted script.
func validTTY(tty string) bool {
	return strings.HasPrefix(tty, "/dev/") && !strings.ContainsAny(tty, "\"\\\n\r,")
}

// splitTabAnswer reads the four numbers the launch script returns.
func splitTabAnswer(out string) (before, after int, front, tab string, ok bool) {
	fields := strings.Split(strings.TrimSpace(out), ",")
	if len(fields) != 4 {
		return 0, 0, "", "", false
	}
	before, err1 := strconv.Atoi(strings.TrimSpace(fields[0]))
	after, err2 := strconv.Atoi(strings.TrimSpace(fields[1]))
	if err1 != nil || err2 != nil {
		return 0, 0, "", "", false
	}
	return before, after, strings.TrimSpace(fields[2]), strings.TrimSpace(fields[3]), true
}

// Stop closes the one recorded tab, and only after proving it exists in our window. Terminal
// exposes no pid for a tab, so the pid is 0 and the caller reports the tab, not a process.
func (n *nativeTerm) Stop(ctx context.Context, place workspaces.TerminalPlace, terminal string, _ ownership.Record) (int, error) {
	if _, err := strconv.Atoi(place.Container); err != nil || strings.ContainsAny(terminal, "\"\n\r") {
		return 0, fmt.Errorf("%w: bad window or tab %q/%q", ErrBadRecord, place.Container, terminal)
	}
	script := fmt.Sprintf(`tell application "Terminal"
set target to missing value
repeat with t in tabs of window id %s
if (tty of t) is "%s" then set target to t
end repeat
if target is missing value then error "no such tab"
close target
end tell`, place.Container, applescriptQuote(terminal))
	if _, err := applescript(ctx, n.run, script); err != nil {
		return 0, terminalAppError(err)
	}
	return 0, nil
}

// Ready says whether the recorded tab still exists in the window. Terminal's scripting does not
// expose the tab's process, so a live agent is proved by its own registration, never here.
func (n *nativeTerm) Ready(ctx context.Context, place workspaces.TerminalPlace, terminal string) (bool, error) {
	if _, err := strconv.Atoi(place.Container); err != nil || strings.ContainsAny(terminal, "\"\n\r") {
		return false, fmt.Errorf("%w: bad window or tab %q/%q", ErrBadRecord, place.Container, terminal)
	}
	script := fmt.Sprintf(`tell application "Terminal" to return (tty of tabs of window id %s) as text`, place.Container)
	out, err := applescript(ctx, n.run, script)
	if err != nil {
		// Only a window Terminal says it does not have is gone. Anything else, a timeout or a
		// busy app, is an error: a caller clears a launch record on "not running".
		if strings.Contains(err.Error(), "(-1728)") {
			return false, nil
		}
		if deniedAutomation(err) {
			return false, terminalAppError(err)
		}
		return false, fmt.Errorf("can't reach Terminal to check window %s: %w", place.Container, err)
	}
	return strings.Contains(out, terminal), nil
}

// deniedAutomation says whether macOS refused Terminal control, which is not a missing window.
func deniedAutomation(err error) bool {
	text := err.Error()
	return strings.Contains(text, "-1743") || strings.Contains(strings.ToLower(text), "not authorized")
}

// terminalAppError turns a denied automation permission into the one message a person can act
// on, and leaves every other failure as it came.
func terminalAppError(err error) error {
	if deniedAutomation(err) {
		return fmt.Errorf("%w: macOS blocks Terminal control; allow Automation for this app in System Settings", ErrUnsupported)
	}
	return err
}

// applescriptQuote makes one literal string safe inside an AppleScript double-quoted literal: a
// backslash and a quote are escaped. A line break would end the literal, so an argument holding
// one is refused by the caller rather than silently split.
func applescriptQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

// Attach opens a Terminal.app window that runs argv, and brings Terminal to the front
// so the user sees it.
func Attach(ctx context.Context, run TermRun, argv []string) error {
	command := ShellLine(argv)
	if strings.ContainsAny(command, "\n\r") {
		return fmt.Errorf("%w: an argument holds a line break", ErrBadRecord)
	}
	_, err := applescript(ctx, run, fmt.Sprintf(`tell application "Terminal"
activate
do script "%s"
end tell`, applescriptQuote(command)))
	if err != nil {
		return terminalAppError(err)
	}
	return nil
}

// terminalAppPane fills a Terminal.app record from the harness's tty and the window that holds
// it. The lookup only reads: it finds the window by tty and never looks at the front window. A
// tty that cannot be read leaves the record as it came; a window Terminal does not name stays empty.
func terminalAppPane(ctx context.Context, run TermRun, rec PaneRecord, pid int) PaneRecord {
	out, err := run(ctx, []string{"ps", "-o", "tty=", "-p", strconv.Itoa(pid)}, "")
	tty := "/dev/" + strings.TrimSpace(out)
	if err != nil || !validTTY(tty) || strings.TrimSpace(out) == "" || strings.Contains(out, "?") {
		return rec
	}
	rec.Backend, rec.Pane = "terminal", tty
	script := fmt.Sprintf(`tell application "Terminal"
repeat with w in windows
repeat with t in tabs of w
if (tty of t) is "%s" then return id of w
end repeat
end repeat
end tell`, applescriptQuote(tty))
	if id, err := applescript(ctx, run, script); err == nil {
		if _, err := strconv.Atoi(strings.TrimSpace(id)); err == nil {
			rec.Window = strings.TrimSpace(id)
		}
	}
	return rec
}

// RenameTab sets the custom title of the one tab whose tty the record holds, inside the recorded
// window. Without both it runs nothing, so no other tab can take the name.
func (n *nativeTerm) RenameTab(ctx context.Context, pane PaneRecord, name string, _ []PaneRecord) error {
	if _, err := strconv.Atoi(pane.Window); err != nil || !validTTY(pane.Pane) || strings.ContainsAny(name, "\n\r") {
		return fmt.Errorf("%w: Terminal.app needs the tab's tty and window", ErrUnsupported)
	}
	script := fmt.Sprintf(`tell application "Terminal"
repeat with t in tabs of window id %s
if (tty of t) is "%s" then set custom title of t to "%s"
end repeat
end tell`, pane.Window, applescriptQuote(pane.Pane), applescriptQuote(name))
	if _, err := applescript(ctx, n.run, script); err != nil {
		return terminalAppError(err)
	}
	return nil
}
