package terminals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// The Rex backend keeps one Rex session per workspace and starts each agent in its own tab. The
// daemon runs under launchd with no REX_SERVER, so the place carries the server address and
// every call names it. Autostart is off: a Rex server nobody opened must not start by itself.

// RexTerm is the Rex implementation of Backend.
type RexTerm struct {
	Run TermRun
}

func init() {
	registerTerminalBackend("rex", func(run TermRun) Backend { return &RexTerm{Run: run} })
}

// Name is the backend name a record carries.
func (t *RexTerm) Name() string { return "rex" }

// rex runs one rex command against the place's server and returns its standard output.
func (t *RexTerm) Rex(ctx context.Context, place workspaces.TerminalPlace, argv ...string) (string, error) {
	if place.Socket == "" {
		return "", fmt.Errorf("%w: a Rex place needs its server address", ErrBadRecord)
	}
	program := place.Program
	if program == "" {
		program = "rex"
	}
	out, err := t.Run(ctx, append([]string{program, "--autostart=false", "-S", place.Socket}, argv...), "")
	if err != nil {
		return "", fmt.Errorf("rex %s: %w", argv[0], err)
	}
	return out, nil
}

// RexServer is how to reach Rex from the daemon, which has neither REX_SERVER nor rex on its PATH.
type RexServer struct {
	Socket  string `json:"socket"`
	Program string `json:"program"`
}

func RexServerPath(dir string) string { return filepath.Join(dir, "rex-server.json") }

// SaveRexServer writes through a temp file, so a reader never sees half a record.
func SaveRexServer(dir string, server RexServer) error {
	data, err := json.Marshal(server)
	if err != nil {
		return err
	}
	return statedir.WriteFile(RexServerPath(dir), string(data))
}

func LoadRexServer(dir string) (RexServer, error) {
	data, err := os.ReadFile(RexServerPath(dir))
	if err != nil {
		return RexServer{}, err
	}
	var server RexServer
	if err := json.Unmarshal(data, &server); err != nil {
		return RexServer{}, fmt.Errorf("%w: %v", ErrBadRecord, err)
	}
	return server, nil
}

// RexServerFromEnv is the server this command runs under. It only works from inside Rex.
func RexServerFromEnv() (RexServer, error) {
	socket := strings.TrimSpace(os.Getenv("REX_SERVER"))
	if socket == "" {
		return RexServer{}, errors.New("REX_SERVER is not set; run this inside a Rex terminal")
	}
	program, err := platform.LookProgram("rex")
	if err != nil {
		return RexServer{}, fmt.Errorf("rex is not on PATH: %w", err)
	}
	return RexServer{Socket: socket, Program: program}, nil
}

// RexSessionOfBlock asks Rex which session holds this pane's block. Rex does not always export
// REX_SESSION, but it always knows the session of its own block. A test swaps it.
var RexSessionOfBlock = func() (string, error) {
	program, err := platform.LookProgram("rex")
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), rexWhoamiTimeout)
	defer cancel()
	out, err := RealTermRun(ctx, []string{program, "--autostart=false", "-S", strings.TrimSpace(os.Getenv("REX_SERVER")), "whoami", "--json"}, "")
	if err != nil {
		return "", err
	}
	var who struct {
		Session string `json:"session_id"`
		Block   string `json:"block_id"`
	}
	if err := json.Unmarshal([]byte(out), &who); err != nil {
		return "", err
	}
	// An answer about another block would name the wrong session, so it counts as none.
	if who.Block != os.Getenv("REX_BLOCK") {
		return "", nil
	}
	return who.Session, nil
}

// rexWhoamiTimeout keeps a slow or stuck Rex from holding up a start.
const rexWhoamiTimeout = 3 * time.Second

// RexSession is the Rex session of this pane: REX_SESSION, else the one Rex names for the
// block. It is "" outside Rex, or when Rex cannot say.
func RexSession() string {
	if s := os.Getenv("REX_SESSION"); s != "" {
		return s
	}
	if os.Getenv("REX_BLOCK") == "" || strings.TrimSpace(os.Getenv("REX_SERVER")) == "" {
		return ""
	}
	s, err := RexSessionOfBlock()
	if err != nil {
		return ""
	}
	return s
}

// NewPlace is a new container record. Only a Rex one needs the server. A missing record
// leaves it empty, and Ensure refuses that with a clear error.
func NewPlace(dir string, w workspaces.Workspace, backend string) workspaces.TerminalPlace {
	place := workspaces.TerminalPlace{Workspace: w.ID, Root: w.Root, Backend: backend}
	if backend == "rex" {
		if server, err := LoadRexServer(dir); err == nil {
			place.Socket, place.Program = server.Socket, server.Program
		}
	}
	return place
}

// Ensure makes the workspace's session or checks the recorded one is still there.
func (t *RexTerm) Ensure(ctx context.Context, place workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	if place.Socket == "" {
		return workspaces.TerminalPlace{}, fmt.Errorf("%w: a Rex place needs its server address", ErrBadRecord)
	}
	if place.Container != "" {
		_, err := t.Rex(ctx, place, "block", "ls", "-s", place.Container, "--json")
		if err == nil {
			return place, nil
		}
		// A closed Rex is no proof the session is gone, so it is not a bad record.
		if strings.Contains(err.Error(), "no Rex server") {
			return workspaces.TerminalPlace{}, err
		}
		if !sessionGone(err, place.Container) {
			return workspaces.TerminalPlace{}, fmt.Errorf("%w: rex could not check session %q: %v", ErrBadRecord, place.Container, err)
		}
		// Rex said this very session is closed. Forget it, and the code below makes a new one.
		place.Container = ""
	}
	if place.Root == "" || !filepath.IsAbs(place.Root) {
		return workspaces.TerminalPlace{}, fmt.Errorf("%w: a Rex session needs an absolute project folder", ErrBadRecord)
	}
	label := "walkie-" + strings.TrimPrefix(place.Workspace, "ws_")
	out, err := t.Rex(ctx, place, "new", label, "--json", "-c", place.Root)
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	var made struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(out), &made); err != nil || made.SessionID == "" {
		return workspaces.TerminalPlace{}, fmt.Errorf("rex new gave no session id: %q", brief.Line(out))
	}
	place.Container = made.SessionID
	place.Backend = "rex"
	return place, nil
}

// Launch opens one tab in the recorded session. Rex keeps every argument literal, so nothing is
// quoted here. A tab opened with no pid to show for it is uncertain, never a retry.
func (t *RexTerm) Launch(ctx context.Context, place workspaces.TerminalPlace, spec LaunchSpec) (LaunchResult, error) {
	argv := append([]string{"run", "-s", place.Container, "--focus=false", "--json", "-c", spec.Dir, "--"}, LaunchArgv(spec)...)
	out, err := t.Rex(ctx, place, argv...)
	if err != nil {
		return LaunchResult{}, err
	}
	var made struct {
		BlockIDs []string `json:"block_ids"`
	}
	if err := json.Unmarshal([]byte(out), &made); err != nil || len(made.BlockIDs) != 1 {
		return LaunchResult{}, fmt.Errorf("%w: rex run gave no block: %q", ErrUncertain, brief.Line(out))
	}
	block := made.BlockIDs[0]
	// The block exists even when its pid cannot be read, so it comes back with the error and
	// the caller can tell the user which tab to close.
	unproved := LaunchResult{Container: place.Container, Terminal: block, State: LaunchUncertain}
	pid, err := t.pid(ctx, place, block)
	if err != nil {
		return unproved, fmt.Errorf("%w: %v", ErrUncertain, err)
	}
	if pid == 0 {
		return unproved, fmt.Errorf("%w: rex shows no process in %s", ErrUncertain, block)
	}
	return LaunchResult{Container: place.Container, Terminal: block, PID: pid, State: LaunchStarted}, nil
}

// pid is the block's own program, 0 when it has none. env and the login shell hand over to the
// agent in the same process, so this is the agent's pid.
func (t *RexTerm) pid(ctx context.Context, place workspaces.TerminalPlace, block string) (int, error) {
	out, err := t.Rex(ctx, place, "block", "call", "process", "-s", place.Container, "--block", block)
	if err != nil {
		return 0, err
	}
	var info struct {
		Child *struct {
			Pid int `json:"pid"`
		} `json:"child"`
	}
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		return 0, fmt.Errorf("rex block call process: %w", err)
	}
	if info.Child == nil {
		return 0, nil
	}
	return info.Child.Pid, nil
}

// blockGone says whether rex answered that the block no longer exists, which differs from rex
// failing to answer: a caller clears a record only on the first.
func blockGone(err error) bool {
	text := err.Error()
	return strings.Contains(text, "block target") && strings.Contains(text, "not found")
}

// sessionGone says whether rex answered that this session no longer exists. Any other failure
// is no proof, and making a second session next to a live one would split the workspace.
func sessionGone(err error, session string) bool {
	return strings.Contains(err.Error(), fmt.Sprintf("session target %q not found", session))
}

// Ready says whether the block still runs a program.
func (t *RexTerm) Ready(ctx context.Context, place workspaces.TerminalPlace, terminal string) (bool, error) {
	pid, err := t.pid(ctx, place, terminal)
	if err != nil {
		if blockGone(err) {
			return false, nil
		}
		return false, err
	}
	return pid > 0, nil
}

// RenameTab puts the name on the one recorded block. The pane record carries the server and the
// program, since the shell that recorded it had REX_* values the daemon lacks.
func (t *RexTerm) RenameTab(ctx context.Context, pane PaneRecord, name string, others []PaneRecord) error {
	place := workspaces.TerminalPlace{Socket: pane.Socket, Program: pane.Program}
	if _, err := t.Rex(ctx, place, "block", "rename", "-s", pane.Session, "--", pane.Pane, name); err != nil {
		return err
	}
	// The window is the tab the user sees. Another walkie session in the same window would lose
	// its name to ours, so the window only takes the name when no other session lives there.
	window, err := t.blockWindow(ctx, place, pane)
	if err != nil {
		return err
	}
	out, err := t.Rex(ctx, place, "block", "ls", "-s", pane.Session, "-w", window, "-q", "--short=false")
	if err != nil {
		return err
	}
	for _, block := range strings.Fields(out) {
		if block != pane.Pane && slices.ContainsFunc(others, func(o PaneRecord) bool {
			return o.Backend == "rex" && o.Pane == block && o.Socket == pane.Socket
		}) {
			return nil
		}
	}
	_, err = t.Rex(ctx, place, "window", "rename", "-s", pane.Session, "--", window, name)
	return err
}

// blockWindow reads the window a block sits in.
func (t *RexTerm) blockWindow(ctx context.Context, place workspaces.TerminalPlace, pane PaneRecord) (string, error) {
	out, err := t.Rex(ctx, place, "block", "inspect", "-s", pane.Session, "--json", "--", pane.Pane)
	if err != nil {
		return "", err
	}
	var got struct {
		Block struct {
			Window string `json:"window_id"`
		} `json:"block"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.Block.Window == "" {
		return "", fmt.Errorf("rex gave no window for block %s", pane.Pane)
	}
	return got.Block.Window, nil
}

// Stop closes the one recorded block, and only while it still runs our launch.
func (t *RexTerm) Stop(ctx context.Context, place workspaces.TerminalPlace, terminal string, want ownership.Record) (int, error) {
	pid, err := t.pid(ctx, place, terminal)
	if err != nil {
		if blockGone(err) {
			return 0, fmt.Errorf("%w: rex no longer has block %s", ErrBadRecord, terminal)
		}
		return 0, err
	}
	if err := ownsPane(want, []int{pid}); err != nil {
		return 0, err
	}
	if _, err := t.Rex(ctx, place, "block", "close", "-s", place.Container, terminal); err != nil {
		return 0, err
	}
	return pid, StoppedProcess(ctx, want)
}

// rexType types literal text into a block, then Enter. rex send keeps the text exact, and --
// keeps text that starts with - from being read as a flag.
func rexType(ctx context.Context, run TermRun, pane PaneRecord, text string) error {
	t := &RexTerm{Run: run}
	place := workspaces.TerminalPlace{Backend: "rex", Container: pane.Session, Socket: pane.Socket, Program: pane.Program}
	if _, err := t.Rex(ctx, place, "send", "-s", pane.Session, "-b", pane.Pane, "--", text); err != nil {
		return err
	}
	_, err := t.Rex(ctx, place, "send-key", "-s", pane.Session, "-b", pane.Pane, "enter")
	return err
}

// RexAttach opens a new Rex session whose one tab runs argv, so the user sees an agent that
// runs elsewhere. Rex keeps every argument literal.
func RexAttach(ctx context.Context, run TermRun, server RexServer, argv []string) error {
	t := &RexTerm{Run: run}
	place := workspaces.TerminalPlace{Backend: "rex", Socket: server.Socket, Program: server.Program}
	_, err := t.Rex(ctx, place, append([]string{"new", "walkie-attach", "--json", "--"}, argv...)...)
	return err
}
