package terminals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"walkie/internal/ownership"
	"walkie/internal/workspaces"
)

// A managed agent lives in a terminal container the daemon recorded: a Herdr workspace, a tmux
// session, or one Terminal.app window. That record is the ownership proof. A restart reuses the
// same container, and no launch ever adopts a container another workspace owns.

// terminalLaunch* are the states one launch can end in. A started process is not a ready agent,
// and an uncertain answer is neither: only the harness's own registration proves an agent
// exists, so Ready asks that separately.
const (
	LaunchStarted   = "started"
	LaunchUncertain = "uncertain"
)

// LaunchSpec is exactly what one launch runs: an absolute folder and an argument vector with no
// shell in between, so a path or argument keeps its spaces, quotes and metacharacters.
type LaunchSpec struct {
	Dir   string
	Argv  []string
	Label string
	// Env is the identity the started agent must inherit: its workspace and role. A backend
	// that cannot pass an environment refuses rather than starting an unbound agent.
	Env map[string]string
}

// LaunchResult is what a backend can prove: its container, its own terminal id, and the pid it
// started. State never claims readiness.
type LaunchResult struct {
	Container string
	Terminal  string
	PID       int
	State     string
	Detail    string
}

var (
	// ErrUnsupported means this machine or this build cannot place a managed agent.
	ErrUnsupported = errors.New("this terminal cannot host managed agents")
	// ErrForeign means the record names a container another workspace owns.
	ErrForeign = errors.New("the recorded container belongs to another workspace")
	// ErrUncertain means the backend may have started something. Nobody retries
	// blindly: a second launch could leave a duplicate process behind.
	ErrUncertain = errors.New("the launch outcome is unknown")
	// ErrBadRecord means the record or its ids cannot be trusted.
	ErrBadRecord = errors.New("the terminal record is not usable")
)

// Backend is what one terminal can do for a workspace.
type Backend interface {
	Name() string
	// Ensure makes the workspace container, or returns the one already recorded for it.
	Ensure(ctx context.Context, place workspaces.TerminalPlace) (workspaces.TerminalPlace, error)
	// Launch starts one process there and reports only what it can prove.
	Launch(ctx context.Context, place workspaces.TerminalPlace, spec LaunchSpec) (LaunchResult, error)
	// Ready says whether that process is still a live agent in the recorded container.
	Ready(ctx context.Context, place workspaces.TerminalPlace, terminal string) (bool, error)
	// Stop gracefully ends that one process and returns its pid. A backend that cannot stop
	// exactly that terminal refuses instead of closing something else.
	Stop(ctx context.Context, place workspaces.TerminalPlace, terminal string, want ownership.Record) (int, error)
}

// tabRenamer is a backend that can put a name on one tab. Not every backend can: herdr-app has
// no rename command. Terminal.app can only through the tty and window its pane record holds.
type tabRenamer interface {
	// RenameTab is not called Rename: Rename on the WhatsApp link renames a group, and a reader
	// must not take one for the other.
	// others are the panes other walkie sessions record, so a tab one of them shares keeps its name.
	RenameTab(ctx context.Context, pane PaneRecord, name string, others []PaneRecord) error
}

// launchProver is a backend whose launch answers before the agent runs. A Ghostty tab is one:
// its shell starts the agent a moment after the tab opens.
type launchProver interface {
	// LaunchedPID waits for one of programs to run in front of the launched terminal. It
	// answers 0 when none does in time, and the caller then has no proof of the agent.
	LaunchedPID(ctx context.Context, res LaunchResult, programs []string) int
}

// LaunchedPID is the process of a launched agent: the one the launch named, or else the one its
// backend finds once the agent runs. 0 means there is no proof of the agent.
func LaunchedPID(ctx context.Context, backend Backend, res LaunchResult, programs []string) int {
	if res.PID != 0 {
		return res.PID
	}
	if prover, ok := backend.(launchProver); ok {
		return prover.LaunchedPID(ctx, res, programs)
	}
	return 0
}

// RenameTab names the tab the pane record points at. It refuses, and runs nothing, when the
// record has no pane id or its backend cannot rename, so no other tab ever gets the name.
func RenameTab(ctx context.Context, run TermRun, pane PaneRecord, name string, others []PaneRecord) error {
	if pane.Pane == "" {
		return fmt.Errorf("%w: no tab id to rename", ErrUnsupported)
	}
	backend, err := BackendFor(pane.Backend, run)
	if err != nil {
		return err
	}
	renamer, ok := backend.(tabRenamer)
	if !ok {
		return fmt.Errorf("%w: %s cannot rename a tab", ErrUnsupported, pane.Backend)
	}
	return renamer.RenameTab(ctx, pane, name, others)
}

// TabTitles reads the names the caller's own tab shows: the pane title and the window name in
// tmux, the block and window labels in Rex. walkie set them with RenameTab, and the terminal
// brings them back after a restart. A name that cannot be read is left out, and another backend
// gives none.
func TabTitles(ctx context.Context, run TermRun, pane PaneRecord) []string {
	if pane.Pane == "" {
		return nil
	}
	switch pane.Backend {
	case "tmux":
		out, err := TmuxResult(ctx, run, pane.Socket, "", "display-message", "-p", "-t", pane.Pane, "#{pane_title}\t#{window_name}\t#{window_panes}")
		if err != nil {
			return nil
		}
		// Only the line end is cut: an empty pane title leaves a leading tab, and cutting it would
		// shift the window name into the pane title place. A name with a tab in it cannot be split
		// safely, so it counts as no name.
		fields := strings.Split(strings.TrimRight(out, "\r\n"), "\t")
		if len(fields) != 3 {
			return nil
		}
		// A split window keeps the name of the first session in it, so its name says nothing
		// about this pane. The window name counts only when this pane is all the window holds.
		if fields[2] == "1" {
			return fields[:2]
		}
		return fields[:1]
	case "rex":
		t := &RexTerm{Run: run}
		place := workspaces.TerminalPlace{Socket: pane.Socket, Program: pane.Program}
		out, err := t.Rex(ctx, place, "block", "inspect", "-s", pane.Session, "--json", "--", pane.Pane)
		if err != nil {
			return nil
		}
		var block struct {
			Block struct {
				Label  string `json:"label"`
				Window string `json:"window_id"`
			} `json:"block"`
		}
		if json.Unmarshal([]byte(out), &block) != nil {
			return nil
		}
		titles := []string{block.Block.Label}
		if block.Block.Window == "" {
			return titles
		}
		// A window with another block in it keeps the name of the first session there, so its
		// label counts only when this block is all the window holds.
		out, err = t.Rex(ctx, place, "block", "ls", "-s", pane.Session, "-w", block.Block.Window, "-q", "--short=false")
		if err != nil || len(strings.Fields(out)) != 1 {
			return titles
		}
		out, err = t.Rex(ctx, place, "window", "inspect", "-s", pane.Session, "--json", "--", block.Block.Window)
		var window struct {
			Label string `json:"label"`
		}
		if err == nil && json.Unmarshal([]byte(out), &window) == nil {
			titles = append(titles, window.Label)
		}
		return titles
	}
	return nil
}

// TermRun runs one command with a literal argument vector and returns its standard output.
type TermRun func(ctx context.Context, argv []string, dir string) (string, error)

// Factories are the backends this release can name. Each adapter registers itself, so a
// record naming a backend this binary lacks is reported, never silently replaced.
var Factories = map[string]func(TermRun) Backend{}

func registerTerminalBackend(name string, make func(TermRun) Backend) {
	Factories[name] = make
}

// BackendFor resolves a recorded backend name to the adapter that implements it.
func BackendFor(name string, run TermRun) (Backend, error) {
	make, ok := Factories[name]
	if !ok || make == nil {
		return nil, fmt.Errorf("%w: %q; this build has %s", ErrUnsupported, name, strings.Join(terminalBackendNames(), ", "))
	}
	return make(run), nil
}

// BackendPrograms is the program each backend runs. A start checks it is on PATH before it
// makes a community, so a missing program never leaves a community with no dispatcher.
var BackendPrograms = map[string]string{"tmux": "tmux", "herdr": "herdr", "herdr-app": "herdr-app", "terminal": "osascript", "rex": "rex", "ghostty": "osascript"}

// terminalBackendNames lists the backends this build can use, sorted for a stable message.
func terminalBackendNames() []string {
	names := make([]string, 0, len(Factories))
	for name := range Factories {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// OwnedPlace refuses a record that belongs to another workspace.
func OwnedPlace(place workspaces.TerminalPlace, workspaceID string) error {
	if place.Workspace != workspaceID {
		return fmt.Errorf("%w: %q, not %q", ErrForeign, place.Workspace, workspaceID)
	}
	return nil
}

// ValidContainer keeps a recorded container to one plain token. It travels as an argument and
// names a file, so no separator, dot pair, control character or leading dash may ride in it.
func ValidContainer(name string) bool {
	if name == "" || len(name) > 128 || strings.HasPrefix(name, "-") || strings.Contains(name, "..") {
		return false
	}
	return !strings.ContainsFunc(name, func(r rune) bool {
		return r < 32 || r == 0x7f || r == '/' || r == '\\' || r == '\u2028' || r == '\u2029'
	})
}

// LoadPlaceFor reads the record of one backend of a workspace. The workspace's own backend
// keeps the plain file; a worker on another backend has one file per backend, since a Rex
// session and a tmux session are two different containers.
func LoadPlaceFor(dir string, w workspaces.Workspace, backend string) (workspaces.TerminalPlace, error) {
	if backend == "" || backend == w.Backend {
		return LoadPlaceIn(dir, w.ID)
	}
	if !KnownBackend(backend) {
		return workspaces.TerminalPlace{}, fmt.Errorf("%w: unknown backend %q", ErrBadRecord, backend)
	}
	path, err := PlacePathIn(dir, w.ID)
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	return readTerminalPlace(strings.TrimSuffix(path, ".json")+"."+backend+".json", w.ID)
}

// SavePlaceFor writes a place to the file LoadPlaceFor reads it from.
func SavePlaceFor(dir string, place workspaces.TerminalPlace, workspaceBackend string) error {
	if place.Backend == workspaceBackend {
		return SavePlaceIn(dir, place)
	}
	path, err := PlacePathIn(dir, place.Workspace)
	if err != nil {
		return err
	}
	return writeTerminalPlace(strings.TrimSuffix(path, ".json")+"."+place.Backend+".json", place)
}

// WorkerTerminal is the backend and container one worker actually started in. Its own saved
// place wins over the workspace's destination for that backend, so a later launch never
// moves an old agent's Ready, stop or resume check. An entry that never saved one keeps
// the workspace's record as its fallback.
func WorkerTerminal(dir string, w workspaces.Workspace, e workspaces.WorkerEntry) (Backend, workspaces.TerminalPlace, error) {
	name := e.Backend
	if name == "" {
		name = w.Backend
	}
	dest, err := LoadPlaceFor(dir, w, name)
	if err != nil {
		return nil, workspaces.TerminalPlace{}, err
	}
	return LaunchTerminal(e.Place, dest, w.ID)
}

// PlaceAfterLaunch is the place to save for an agent whose launch started. A backend can open
// the agent somewhere other than the container it was given, like a new Terminal.app window.
// The agent's checks must look there, so an answer that names a container wins. An empty answer
// keeps the saved place. Only this agent's copy changes; the workspace's own record stays.
func PlaceAfterLaunch(saved workspaces.TerminalPlace, res LaunchResult) workspaces.TerminalPlace {
	if res.Container != "" {
		saved.Container = res.Container
	}
	return saved
}

// LaunchTerminal is the backend and place one agent actually started in. A destination a
// later launch changed never moves an old agent, so a saved place this workspace owns wins
// over the destination the caller passes in. An empty place is an older record that never
// saved one, and the destination is the fallback. Anything else that cannot be trusted is
// refused, so no old process is ever addressed in the wrong container.
func LaunchTerminal(saved, dest workspaces.TerminalPlace, workspaceID string) (Backend, workspaces.TerminalPlace, error) {
	place := dest
	if saved != (workspaces.TerminalPlace{}) {
		if err := launchPlaceValid(saved, workspaceID); err != nil {
			return nil, workspaces.TerminalPlace{}, err
		}
		place = saved
	}
	backend, err := BackendFor(place.Backend, RealTermRun)
	if err != nil {
		return nil, workspaces.TerminalPlace{}, err
	}
	return backend, place, nil
}

// OwnTerminal is the backend and place an agent with its own saved place is checked in. A
// place on the workspace's own backend keeps the backend the caller already holds for it, so
// the check runs where the caller's launch runs; a place on another backend gets its own.
func OwnTerminal(w workspaces.Workspace, backend Backend, saved, dest workspaces.TerminalPlace) (Backend, workspaces.TerminalPlace, error) {
	if saved.Backend != w.Backend {
		return LaunchTerminal(saved, dest, w.ID)
	}
	if err := launchPlaceValid(saved, w.ID); err != nil {
		return nil, workspaces.TerminalPlace{}, err
	}
	return backend, saved, nil
}

// launchPlaceValid refuses a saved place that cannot name this workspace's container: one
// another workspace owns, one no backend of this release can run, or one whose container
// id could not travel as one argument.
func launchPlaceValid(place workspaces.TerminalPlace, workspaceID string) error {
	if err := OwnedPlace(place, workspaceID); err != nil {
		return err
	}
	if !KnownBackend(place.Backend) {
		return fmt.Errorf("%w: unknown backend %q", ErrBadRecord, place.Backend)
	}
	if !ValidContainer(place.Container) {
		return fmt.Errorf("%w: bad container %q", ErrBadRecord, place.Container)
	}
	return nil
}

// PlacePathIn is the file one workspace's record lives in. Both ids are checked before
// anything touches the disk, so no record can escape the state folder.
func PlacePathIn(dir, workspaceID string) (string, error) {
	if !workspaces.IDPattern.MatchString(workspaceID) {
		return "", fmt.Errorf("%w: bad workspace id %q", ErrBadRecord, workspaceID)
	}
	return filepath.Join(dir, "terminals", workspaceID+".json"), nil
}

// terminalSaveMu keeps this process's own saves from sharing one temp name.
var terminalSaveMu sync.Mutex

// SavePlaceIn writes one record whole: a temp file renamed over the old one. A crash
// leaves the old record or the new one, never half of either.
func SavePlaceIn(dir string, place workspaces.TerminalPlace) error {
	path, err := PlacePathIn(dir, place.Workspace)
	if err != nil {
		return err
	}
	return writeTerminalPlace(path, place)
}

func writeTerminalPlace(path string, place workspaces.TerminalPlace) error {
	if !KnownBackend(place.Backend) {
		return fmt.Errorf("%w: unknown backend %q", ErrBadRecord, place.Backend)
	}
	if !ValidContainer(place.Container) {
		return fmt.Errorf("%w: bad container %q", ErrBadRecord, place.Container)
	}
	if place.Root != "" && !filepath.IsAbs(place.Root) {
		return fmt.Errorf("%w: container root %q is not absolute", ErrBadRecord, place.Root)
	}
	if place.Created.IsZero() {
		place.Created = time.Now().UTC()
	}
	data, err := json.Marshal(place)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	terminalSaveMu.Lock()
	defer terminalSaveMu.Unlock()
	tmp := fmt.Sprintf("%s.tmp-%d", path, os.Getpid())
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// LoadPlaceIn reads one record. A missing record is no container yet; a broken or
// foreign one is refused, so a launch never guesses which container it owns.
func LoadPlaceIn(dir, workspaceID string) (workspaces.TerminalPlace, error) {
	path, err := PlacePathIn(dir, workspaceID)
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	return readTerminalPlace(path, workspaceID)
}

func readTerminalPlace(path, workspaceID string) (workspaces.TerminalPlace, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	var place workspaces.TerminalPlace
	if err := json.Unmarshal(data, &place); err != nil {
		return workspaces.TerminalPlace{}, fmt.Errorf("%w: %v", ErrBadRecord, err)
	}
	if err := OwnedPlace(place, workspaceID); err != nil {
		return workspaces.TerminalPlace{}, err
	}
	if !ValidContainer(place.Container) {
		return workspaces.TerminalPlace{}, fmt.Errorf("%w: bad container %q", ErrBadRecord, place.Container)
	}
	return place, nil
}

// LaunchArgv is the command a backend types: the inherited identity as env assignments, then
// the configured argv. Every backend that types into a shell starts the agent with the same
// variables, so its own walkie start binds the right workspace and role. The shell may hold
// another conversation's Claude Code values, so env drops those first.
func LaunchArgv(spec LaunchSpec) []string {
	keys := make([]string, 0, len(spec.Env))
	for k := range spec.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	argv := []string{"env"}
	for _, name := range SessionVars {
		argv = append(argv, "-u", name)
	}
	for _, k := range keys {
		argv = append(argv, k+"="+spec.Env[k])
	}
	return append(argv, spec.Argv...)
}

// RealTermRun is what every production caller hands a terminal backend. Tests replace it, so a
// test that provisions a workspace never opens a real terminal window on the machine.
var RealTermRun TermRun = OsTermRun

// osTermWaitDelay is how long a finished or killed command gets to let go of its output pipe.
// A leftover child can keep the pipe open, and 2 s is long enough for a slow command to flush
// and short enough that a stuck one does not hold up the launch.
const osTermWaitDelay = 2 * time.Second

// OsTermRun runs one real command with its literal argument vector.
func OsTermRun(ctx context.Context, argv []string, dir string) (string, error) {
	return osTermRunWithin(ctx, argv, dir, osTermWaitDelay)
}

// osTermRunWithin is OsTermRun with the wait delay named, so a test can use a short one.
func osTermRunWithin(ctx context.Context, argv []string, dir string, delay time.Duration) (string, error) {
	if len(argv) == 0 {
		return "", fmt.Errorf("no command to run")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if dir != "" {
		cmd.Dir = dir
	}
	// A child the command leaves behind can keep stdout open. Without a limit, Output would hang
	// on it past the timeout.
	cmd.WaitDelay = delay
	out, err := cmd.Output()
	// ErrWaitDelay means the command exited clean and only a leftover child held the pipe.
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	// What the command printed on failure is the only way to tell a closed window from a
	// refused permission, so it goes into the error.
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if text := strings.TrimSpace(string(exitErr.Stderr)); text != "" {
			err = fmt.Errorf("%w: %s", err, text)
		}
	}
	return string(out), err
}

// ShellLine is one command line a POSIX shell runs with exactly these arguments: every argument
// is single-quoted and an inner quote becomes '\”. No metacharacter in an argument can then
// change what the launched process receives.
func ShellLine(argv []string) string {
	parts := make([]string, len(argv))
	for i, arg := range argv {
		parts[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	return strings.Join(parts, " ")
}

// ErrPaneReplaced says a pane no longer runs the process walkie launched there.
var ErrPaneReplaced = errors.New("pane now runs something else")

// ownsPane checks that one of the pane's processes is the one walkie launched: the same pid,
// started at the same time. A pid alone is not enough, since a later program can get it.
func ownsPane(want ownership.Record, pids []int) error {
	if want.Pid <= 0 || want.Start == 0 {
		return fmt.Errorf("%w: walkie recorded no process for it; close it by hand", ErrPaneReplaced)
	}
	for _, pid := range pids {
		if pid != want.Pid {
			continue
		}
		if alive, why := ownership.State(want); alive && why == "" {
			return nil
		}
	}
	return fmt.Errorf("%w; it was left open", ErrPaneReplaced)
}

// stopPollWindow is how long a process gets to exit after its pane closed. A harness needs a
// moment to flush and quit, and two seconds is more than that without stalling a stop.
const stopPollWindow = 2 * time.Second

// stopPollStep is the pause between two looks at the process. It is short enough that a stop
// is seen soon after the process ends, and long enough that the loop does not spin the CPU.
const stopPollStep = 100 * time.Millisecond

// StoppedProcess checks the launched process is gone after its pane closed. A process that
// outlives its pane, or is still there when ctx or the poll window ends, is reported, never
// called stopped.
func StoppedProcess(ctx context.Context, want ownership.Record) error {
	ctx, cancel := context.WithTimeout(ctx, stopPollWindow)
	defer cancel()
	for {
		alive, why := ownership.State(want)
		if why != "" {
			return fmt.Errorf("the pane closed but walkie %s", why)
		}
		if !alive {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the pane closed but process %d still runs", want.Pid)
		case <-time.After(stopPollStep):
		}
	}
}

// TypeInto types text into one pane as literal text, then presses Enter. Each step is its own
// argv list, never a shell line. When the text does not go in, Enter is never pressed, so half a
// command cannot run. A pane walkie cannot type into is ErrUnsupported.
func TypeInto(ctx context.Context, run TermRun, pane PaneRecord, text string) error {
	if pane.Pane == "" {
		return fmt.Errorf("%w: no pane is recorded", ErrUnsupported)
	}
	switch pane.Backend {
	case "tmux":
		return tmuxType(ctx, run, pane.Socket, pane.Pane, text)
	case "herdr":
		return herdrType(ctx, run, pane.Pane, text)
	case "rex":
		return rexType(ctx, run, pane, text)
	}
	return fmt.Errorf("%w: walkie cannot type into a %q pane", ErrUnsupported, pane.Backend)
}

// PressEscape presses Esc once in one pane, to stop the agent's running turn. It sends no text
// and no Enter. Only tmux and rex get it: walkie cannot read a herdr screen yet, so it could not
// tell whether the Esc landed.
func PressEscape(ctx context.Context, run TermRun, pane PaneRecord) error {
	if pane.Pane == "" {
		return fmt.Errorf("%w: no pane is recorded", ErrUnsupported)
	}
	switch pane.Backend {
	case "tmux":
		_, err := TmuxResult(ctx, run, pane.Socket, "", "send-keys", "-t", pane.Pane, "Escape")
		return err
	case "rex":
		t := &RexTerm{Run: run}
		place := workspaces.TerminalPlace{Backend: "rex", Container: pane.Session, Socket: pane.Socket, Program: pane.Program}
		_, err := t.Rex(ctx, place, "send-key", "-s", pane.Session, "-b", pane.Pane, "escape")
		return err
	}
	return fmt.Errorf("%w: walkie cannot press Esc in a %q pane", ErrUnsupported, pane.Backend)
}
