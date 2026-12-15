package harnessrt

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/ownership"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

func TestTmuxTerminalBackend(t *testing.T) {
	const workspaceID = "ws_ab12cd34ef56ab78"
	const session = "walkie-ab12cd34ef56ab78"
	root := "/tmp/project with spaces"

	t.Run("one dedicated session is made and reused", func(t *testing.T) {
		has := false
		var made []string
		run := &cannedRun{answer: func(argv []string) (string, error) {
			switch {
			case argIs(argv, "new-session"):
				has = true
				made = argv
				return "", nil
			case argIs(argv, "has-session"):
				if !has {
					return "", errors.New("no session")
				}
				return "", nil
			}
			return "", errors.New("unexpected call " + strings.Join(argv, " "))
		}}
		b, err := terminals.BackendFor("tmux", run.run)
		if err != nil {
			t.Fatal(err)
		}
		first, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "tmux"})
		if err != nil {
			t.Fatalf("first ensure: %v", err)
		}
		if first.Container != session {
			t.Fatalf("session %q", first.Container)
		}
		if !hasArg(made, root) {
			t.Fatalf("new-session did not pass the folder literally: %v", made)
		}
		// A second start over the same workspace reuses the session and creates nothing.
		again, err := b.Ensure(context.Background(), first)
		if err != nil {
			t.Fatalf("second ensure: %v", err)
		}
		if again.Container != session {
			t.Fatalf("reuse changed the session: %+v", again)
		}
		sessions := 0
		for _, call := range run.calls {
			if argIs(call, "new-session") {
				sessions++
			}
		}
		if sessions != 1 {
			t.Fatalf("the workspace made %d sessions: %v", sessions, run.calls)
		}
	})

	t.Run("a new session is made when tmux says the recorded one is gone", func(t *testing.T) {
		for name, answer := range map[string]string{
			"session missing": "exit status 1: can't find session: " + session,
			"server missing":  "exit status 1: no server running on /tmp/tmux-0/default",
			// After a reboot the socket file is gone, and tmux says so this way.
			"socket missing": "exit status 1: error connecting to /private/tmp/tmux-501/default (No such file or directory)",
		} {
			run := &cannedRun{answer: func(argv []string) (string, error) {
				if argIs(argv, "has-session") {
					return "", errors.New(answer)
				}
				return "", nil
			}}
			b, _ := terminals.BackendFor("tmux", run.run)
			got, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "tmux", Container: "walkie-gone"})
			if err != nil || got.Container != session || got.Backend != "tmux" {
				t.Fatalf("%s: ensure %+v %v", name, got, err)
			}
			has, made := 0, 0
			for _, call := range run.calls {
				if argIs(call, "has-session") {
					has++
				}
				if argIs(call, "new-session") {
					made++
				}
			}
			if has != 1 || made != 1 || !argIs(run.calls[0], "has-session") {
				t.Fatalf("%s: calls %v", name, run.calls)
			}
		}
	})

	t.Run("a session tmux fails on without a definite answer is refused and nothing is made", func(t *testing.T) {
		for name, failure := range map[string]error{
			"plain error":  errors.New("no session"),
			"timeout":      context.DeadlineExceeded,
			"tmux missing": errors.New("exec: \"tmux\": executable file not found in $PATH"),
			// A socket we may not open says nothing about the session being gone.
			"socket denied": errors.New("exit status 1: error connecting to /private/tmp/tmux-501/default (Permission denied)"),
		} {
			run := &cannedRun{answer: func([]string) (string, error) { return "", failure }}
			b, _ := terminals.BackendFor("tmux", run.run)
			_, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "tmux", Container: session})
			if !errors.Is(err, terminals.ErrBadRecord) {
				t.Fatalf("%s: lost session: %v", name, err)
			}
			// The real error stays in the message, so a timeout does not read like gone.
			if !strings.Contains(err.Error(), failure.Error()) {
				t.Fatalf("%s: real error dropped from %q", name, err)
			}
			if len(run.calls) != 1 || argIs(run.calls[0], "new-session") {
				t.Fatalf("%s: calls %v", name, run.calls)
			}
		}
	})

	t.Run("a launch returns its pane and the pid tmux reports", func(t *testing.T) {
		run := &cannedRun{answer: func(argv []string) (string, error) {
			switch {
			case argIs(argv, "new-window"):
				return " %1\n", nil
			case argIs(argv, "list-panes"):
				return "%1\t4242\tcodex\n", nil
			}
			return "", errors.New("unexpected call " + strings.Join(argv, " "))
		}}
		b, _ := terminals.BackendFor("tmux", run.run)
		owner := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "tmux", Container: session}
		res, err := b.Launch(context.Background(), owner, terminals.LaunchSpec{Dir: root, Argv: []string{"codex", "--yolo"}, Label: "agent"})
		if err != nil {
			t.Fatalf("launch: %v", err)
		}
		if res.Terminal != "%1" || res.PID != 4242 || res.State != terminals.LaunchStarted {
			t.Fatalf("launch result %+v", res)
		}
		// The window command is one literal line with every argument quoted.
		var window []string
		for _, call := range run.calls {
			if argIs(call, "new-window") {
				window = call
			}
		}
		// The line drops another conversation's Claude Code values first, then runs the agent.
		if len(window) == 0 || !strings.HasPrefix(window[len(window)-1], "'env' '-u' 'CLAUDECODE' ") || !strings.HasSuffix(window[len(window)-1], " 'codex' '--yolo'") {
			t.Fatalf("new-window command %v", window)
		}
		if ready, err := b.Ready(context.Background(), owner, res.Terminal); err != nil || !ready {
			t.Fatalf("ready: %v %v", ready, err)
		}
	})

	t.Run("a pane back at its shell is not ready", func(t *testing.T) {
		run := &cannedRun{answer: func([]string) (string, error) { return "%1\t99\tzsh\n", nil }}
		b, _ := terminals.BackendFor("tmux", run.run)
		owner := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "tmux", Container: session}
		if ready, err := b.Ready(context.Background(), owner, "%1"); err != nil || ready {
			t.Fatalf("shell pane counted as ready: %v %v", ready, err)
		}
	})

	t.Run("a rejected launch is reported", func(t *testing.T) {
		run := &cannedRun{answer: func([]string) (string, error) { return "", errors.New("can't find session") }}
		b, _ := terminals.BackendFor("tmux", run.run)
		owner := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "tmux", Container: session}
		if _, err := b.Launch(context.Background(), owner, terminals.LaunchSpec{Dir: root, Argv: []string{"codex"}}); err == nil {
			t.Fatal("a rejected launch looked successful")
		}
	})

	t.Run("an empty pane answer is uncertain", func(t *testing.T) {
		run := &cannedRun{answer: func([]string) (string, error) { return "", nil }}
		b, _ := terminals.BackendFor("tmux", run.run)
		owner := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "tmux", Container: session}
		if _, err := b.Launch(context.Background(), owner, terminals.LaunchSpec{Dir: root, Argv: []string{"codex"}}); !errors.Is(err, terminals.ErrUncertain) {
			t.Fatalf("empty pane answer: %v", err)
		}
	})
}

// A workspace made on a non-default socket keeps using it. The record names the server, so a
// daemon that later runs without that environment still finds the session instead of making a
// second one next to it.
func TestTmuxKeepsTheRecordedSocket(t *testing.T) {
	const workspaceID = "ws_ab12cd34ef56ab78"
	const session = "walkie-ab12cd34ef56ab78"
	const sock = "/private/tmp/tmux-501/other"
	root := "/tmp/project with spaces"
	var made bool
	run := &cannedRun{answer: func(argv []string) (string, error) {
		switch {
		case argIs(argv, "has-session"):
			if !hasArg(argv, sock) {
				return "", errors.New("can't find session: " + session)
			}
			return "", nil
		case argIs(argv, "new-session"):
			made = true
			return "", nil
		case argIs(argv, "display-message"):
			return sock + "\n", nil
		}
		return "", errors.New("unexpected call " + strings.Join(argv, " "))
	}}
	b, err := terminals.BackendFor("tmux", run.run)
	if err != nil {
		t.Fatal(err)
	}
	place := workspaces.TerminalPlace{Workspace: workspaceID, Root: root, Backend: "tmux", Container: session, Socket: sock}
	got, err := b.Ensure(context.Background(), place)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if made {
		t.Fatalf("the recorded session was not found on its own socket: %v", run.calls)
	}
	if got.Container != session || got.Socket != sock {
		t.Fatalf("place %+v", got)
	}
}

// A new session records the socket it was made on, so every later command can reach it.
func TestTmuxRecordsTheSocketOfANewSession(t *testing.T) {
	const workspaceID = "ws_ab12cd34ef56ab78"
	const sock = "/private/tmp/tmux-501/default"
	run := &cannedRun{answer: func(argv []string) (string, error) {
		switch {
		case argIs(argv, "new-session"):
			return "", nil
		case argIs(argv, "display-message"):
			return sock + "\n", nil
		}
		return "", errors.New("unexpected call " + strings.Join(argv, " "))
	}}
	b, _ := terminals.BackendFor("tmux", run.run)
	got, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: "/tmp/x", Backend: "tmux"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Socket != sock {
		t.Fatalf("socket %q, want %q", got.Socket, sock)
	}
	// A server that cannot name its socket leaves the record as it was, and the start goes on.
	run = &cannedRun{answer: func(argv []string) (string, error) {
		switch {
		case argIs(argv, "new-session"):
			return "", nil
		case argIs(argv, "display-message"):
			return "", errors.New("old tmux")
		}
		return "", errors.New("unexpected call " + strings.Join(argv, " "))
	}}
	b, _ = terminals.BackendFor("tmux", run.run)
	got, err = b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: "/tmp/x", Backend: "tmux"})
	if err != nil || got.Socket != "" {
		t.Fatalf("place %+v, err %v; want no socket and no error", got, err)
	}
}

// Every tmux command walkie runs against a recorded workspace names that workspace's socket.
func TestTmuxCommandsUseTheRecordedSocket(t *testing.T) {
	const workspaceID = "ws_ab12cd34ef56ab78"
	const session = "walkie-ab12cd34ef56ab78"
	const sock = "/private/tmp/tmux-501/default"
	at := time.Unix(1000, 0)
	procs := map[int]fakeProc{9800201: {ppid: 1, command: "codex", start: lstart(at)}}
	useFakeProcs(t, procs)
	run := &cannedRun{answer: func(argv []string) (string, error) {
		switch {
		case argIs(argv, "list-panes"):
			return "%1\t9800201\tcodex\n", nil
		case argIs(argv, "new-window"):
			return "%1\n", nil
		case argIs(argv, "kill-pane"):
			delete(procs, 9800201)
			return "", nil
		}
		return "", errors.New("unexpected call " + strings.Join(argv, " "))
	}}
	b, _ := terminals.BackendFor("tmux", run.run)
	place := workspaces.TerminalPlace{Workspace: workspaceID, Root: "/tmp/x", Backend: "tmux", Container: session, Socket: sock}
	if _, err := b.Launch(context.Background(), place, terminals.LaunchSpec{Dir: "/tmp/x", Argv: []string{"codex"}, Label: "agent"}); err != nil {
		t.Fatal(err)
	}
	if ready, err := b.Ready(context.Background(), place, "%1"); err != nil || !ready {
		t.Fatalf("ready %v %v", ready, err)
	}
	if _, err := b.Stop(context.Background(), place, "%1", ownership.Record{Pid: 9800201, Start: at.Unix()}); err != nil {
		t.Fatal(err)
	}
	for _, call := range run.calls {
		if !socketArg(call, sock) {
			t.Fatalf("call without the recorded socket: %v", call)
		}
	}
}

// socketArg says whether argv names socket right after a -S.
func socketArg(argv []string, socket string) bool {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "-S" && argv[i+1] == socket {
			return true
		}
	}
	return false
}

// A server that cannot name its socket, or names something that is not a path, leaves the
// socket the record already holds.
func TestTmuxKeepsTheSocketItAlreadyHas(t *testing.T) {
	run := &cannedRun{answer: func(argv []string) (string, error) {
		switch {
		case argIs(argv, "new-session"):
			return "", nil
		case argIs(argv, "display-message"):
			return "../not-a-path", nil
		}
		return "", errors.New("unexpected call " + strings.Join(argv, " "))
	}}
	b, _ := terminals.BackendFor("tmux", run.run)
	// The socket's folder is still there: only a restart takes it away.
	old := filepath.Join(t.TempDir(), "sock")
	got, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: "ws_ab12cd34ef56ab78", Root: "/tmp/x", Backend: "tmux", Socket: old})
	if err != nil || got.Socket != old {
		t.Fatalf("place %+v, err %v; want the recorded socket kept", got, err)
	}
}

// A failed tmux call names the subcommand it ran, never the -S that carries the socket.
func TestTmuxErrorNamesTheSubcommand(t *testing.T) {
	run := &cannedRun{answer: func([]string) (string, error) {
		return "", errors.New("error connecting to /tmp/x (Permission denied)")
	}}
	b, _ := terminals.BackendFor("tmux", run.run)
	_, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: "ws_ab12cd34ef56ab78", Root: "/tmp/x", Backend: "tmux", Container: "walkie-x", Socket: "/s"})
	if err == nil || !strings.Contains(err.Error(), "tmux has-session:") {
		t.Fatalf("error %v, want it to name has-session", err)
	}
}

// A server that cannot answer keeps the recorded socket, so a later command still reaches it.
func TestTmuxKeepsTheSocketWhenTheAnswerFails(t *testing.T) {
	run := &cannedRun{answer: func(argv []string) (string, error) {
		switch {
		case argIs(argv, "new-session"):
			return "", nil
		case argIs(argv, "display-message"):
			return "", errors.New("old tmux")
		}
		return "", errors.New("unexpected call " + strings.Join(argv, " "))
	}}
	b, _ := terminals.BackendFor("tmux", run.run)
	// The socket's folder is still there: only a restart takes it away.
	old := filepath.Join(t.TempDir(), "sock")
	got, err := b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: "ws_ab12cd34ef56ab78", Root: "/tmp/x", Backend: "tmux", Socket: old})
	if err != nil || got.Socket != old {
		t.Fatalf("place %+v, err %v; want the recorded socket kept", got, err)
	}
}

// After a restart the folder that held a recorded tmux socket is gone. tmux makes its own
// folder only for a name given with -L, never for a path given with -S. So only a socket in
// this user's own tmux folder comes back, and any other path is refused without making it.
func TestTmuxEnsureAfterRestart(t *testing.T) {
	const workspaceID = "ws_ab12cd34ef56ab78"
	uid := strconv.Itoa(os.Getuid())
	gone := func(sock string) error {
		return errors.New("error connecting to " + sock + " (No such file or directory)")
	}
	// lostServer answers like a tmux whose server and socket folder went away in a restart.
	lostServer := func(sock, reported string) *cannedRun {
		return &cannedRun{answer: func(argv []string) (string, error) {
			switch {
			case argIs(argv, "has-session"):
				return "", gone(sock)
			case argIs(argv, "new-session") && argIs(argv, "-S"):
				return "", errors.New("error creating " + sock + " (No such file or directory)")
			case argIs(argv, "new-session"):
				return "", nil
			case argIs(argv, "display-message"):
				return reported + "\n", nil
			}
			return "", errors.New("unexpected call " + strings.Join(argv, " "))
		}}
	}
	ensure := func(run *cannedRun, sock string) (workspaces.TerminalPlace, error) {
		b, _ := terminals.BackendFor("tmux", run.run)
		return b.Ensure(context.Background(), workspaces.TerminalPlace{Workspace: workspaceID, Root: "/tmp/x", Backend: "tmux", Container: "walkie-ab12cd34ef56ab78", Socket: sock})
	}
	made := func(run *cannedRun) []string {
		for _, c := range run.calls {
			if argIs(c, "new-session") {
				return c
			}
		}
		return nil
	}

	t.Run("this user's default folder comes back through -L", func(t *testing.T) {
		base := t.TempDir()
		t.Setenv("TMUX_TMPDIR", base)
		sock := filepath.Join(base, "tmux-"+uid, "default")
		// The new server may spell its socket another way, like /private/tmp for /tmp. The
		// record must hold what the server says, not the old spelling.
		reported := "/private" + sock
		run := lostServer(sock, reported)
		got, err := ensure(run, sock)
		if err != nil {
			t.Fatal(err)
		}
		call := made(run)
		if !argIs(call, "-L") || !argIs(call, "default") || argIs(call, "-S") {
			t.Fatalf("new session ran %q, want -L default and no -S", call)
		}
		if got.Socket != reported || got.Container != "walkie-ab12cd34ef56ab78" {
			t.Fatalf("place %+v, want the reported socket %q", got, reported)
		}
	})
	t.Run("a named server in the default folder keeps its name", func(t *testing.T) {
		base := t.TempDir()
		t.Setenv("TMUX_TMPDIR", base)
		sock := filepath.Join(base, "tmux-"+uid, "work")
		run := lostServer(sock, sock)
		if _, err := ensure(run, sock); err != nil {
			t.Fatal(err)
		}
		if call := made(run); !argIs(call, "-L") || !argIs(call, "work") {
			t.Fatalf("new session ran %q, want -L work", call)
		}
	})
	t.Run("a socket recorded through a symlinked tmp folder is still the default", func(t *testing.T) {
		// macOS records /private/tmp for /tmp; either spelling is this user's folder.
		real := t.TempDir()
		link := filepath.Join(t.TempDir(), "tmp")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ env, recorded string }{{link, real}, {real, link}} {
			t.Setenv("TMUX_TMPDIR", tc.env)
			sock := filepath.Join(tc.recorded, "tmux-"+uid, "default")
			run := lostServer(sock, sock)
			if _, err := ensure(run, sock); err != nil {
				t.Fatalf("TMUX_TMPDIR %s, socket %s: %v", tc.env, sock, err)
			}
			if call := made(run); !argIs(call, "-L") {
				t.Fatalf("TMUX_TMPDIR %s, socket %s: new session ran %q, want -L", tc.env, sock, call)
			}
		}
	})
	t.Run("a custom socket whose folder is still there keeps -S", func(t *testing.T) {
		t.Setenv("TMUX_TMPDIR", t.TempDir())
		sock := filepath.Join(t.TempDir(), "my.sock")
		run := &cannedRun{answer: func(argv []string) (string, error) {
			switch {
			case argIs(argv, "has-session"):
				return "", gone(sock)
			case argIs(argv, "new-session"), argIs(argv, "display-message"):
				return sock + "\n", nil
			}
			return "", errors.New("unexpected call " + strings.Join(argv, " "))
		}}
		if _, err := ensure(run, sock); err != nil {
			t.Fatal(err)
		}
		if call := made(run); !argIs(call, "-S") || argIs(call, "-L") {
			t.Fatalf("new session ran %q, want -S and no -L", call)
		}
	})
	for _, tc := range []struct {
		name string
		sock func(base string) string
	}{
		{"a custom socket whose folder is gone", func(base string) string { return filepath.Join(base, "gone", "my.sock") }},
		{"another user's folder", func(base string) string { return filepath.Join(base, "tmux-"+strconv.Itoa(os.Getuid()+1), "default") }},
		{"a folder that only starts like ours", func(base string) string { return filepath.Join(base, "tmux-"+uid+"x", "default") }},
		{"a base that only starts like ours", func(base string) string { return filepath.Join(base+"x", "tmux-"+uid, "default") }},
		{"a path that climbs out and back", func(base string) string { return base + "/tmux-" + uid + "/../tmux-" + uid + "/default" }},
		{"a folder below ours", func(base string) string { return filepath.Join(base, "tmux-"+uid, "deeper", "default") }},
	} {
		t.Run(tc.name+" is refused without making a folder", func(t *testing.T) {
			base := t.TempDir()
			t.Setenv("TMUX_TMPDIR", base)
			sock := tc.sock(base)
			run := lostServer(sock, sock)
			_, err := ensure(run, sock)
			if err == nil || !errors.Is(err, terminals.ErrBadRecord) || !strings.Contains(err.Error(), filepath.Dir(sock)) {
				t.Fatalf("got %v, want a bad record naming the folder %s", err, filepath.Dir(sock))
			}
			if call := made(run); call != nil {
				t.Fatalf("a refused socket still ran %q", call)
			}
			if _, statErr := os.Stat(filepath.Dir(sock)); !os.IsNotExist(statErr) {
				t.Fatalf("the folder %s was made", filepath.Dir(sock))
			}
		})
	}
	t.Run("a live server keeps its record and makes nothing", func(t *testing.T) {
		base := t.TempDir()
		t.Setenv("TMUX_TMPDIR", base)
		sock := filepath.Join(base, "tmux-"+uid, "default")
		run := &cannedRun{answer: func(argv []string) (string, error) { return "", nil }}
		got, err := ensure(run, sock)
		if err != nil || got.Socket != sock || made(run) != nil {
			t.Fatalf("place %+v, err %v, calls %q", got, err, run.calls)
		}
	})
	t.Run("an answer that proves nothing refuses", func(t *testing.T) {
		base := t.TempDir()
		t.Setenv("TMUX_TMPDIR", base)
		sock := filepath.Join(base, "tmux-"+uid, "default")
		run := &cannedRun{answer: func(argv []string) (string, error) { return "", errors.New("server exited unexpectedly") }}
		if _, err := ensure(run, sock); !errors.Is(err, terminals.ErrBadRecord) || made(run) != nil {
			t.Fatalf("err %v, calls %q", err, run.calls)
		}
	})
}

// The daemon runs with no locale. Without -u, tmux then prints a tab in -F output as "_", and
// walkie reads no panes. So every tmux command walkie builds must ask for UTF-8 first.
func TestTmuxCallsStartWithUTF8(t *testing.T) {
	run := &cannedRun{answer: func([]string) (string, error) { return "", nil }}
	ctx := context.Background()
	if _, err := terminals.TmuxResult(ctx, run.run, "", "", "list-panes"); err != nil {
		t.Fatal(err)
	}
	if _, err := terminals.TmuxResult(ctx, run.run, "/s", "", "list-panes"); err != nil {
		t.Fatal(err)
	}
	// A server lost in a restart comes back through -L, the other way walkie calls tmux.
	base := t.TempDir()
	t.Setenv("TMUX_TMPDIR", base)
	sock := filepath.Join(base, "tmux-"+strconv.Itoa(os.Getuid()), "default")
	lost := &cannedRun{answer: func(argv []string) (string, error) {
		if argIs(argv, "has-session") {
			return "", errors.New("error connecting to " + sock + " (No such file or directory)")
		}
		return "", nil
	}}
	b, _ := terminals.BackendFor("tmux", lost.run)
	if _, err := b.Ensure(ctx, workspaces.TerminalPlace{Workspace: "ws_ab12cd34ef56ab78", Root: "/tmp/x", Backend: "tmux", Container: "walkie-x", Socket: sock}); err != nil {
		t.Fatal(err)
	}
	if !argIs(lost.calls[1], "-L") {
		t.Fatalf("the restart path did not use -L: %q", lost.calls)
	}
	for _, call := range append(run.calls, lost.calls...) {
		if len(call) < 2 || call[0] != "tmux" || call[1] != "-u" {
			t.Fatalf("tmux call %q does not start with tmux -u", call)
		}
	}
}

// terminals.TmuxPanes reads a real tmux server from a process with no LANG or LC_ setting, the way the
// daemon runs under launchd. The server is a private one on its own socket, and only it is
// killed at the end.
func TestTmuxPanesReadsARealServerWithNoLocale(t *testing.T) {
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not installed")
	}
	// A socket path on macOS must stay short, so it lives right under /tmp.
	dir, err := os.MkdirTemp("/tmp", "wt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	bare := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// bareRun runs a command with only PATH and HOME set, like the daemon does.
	bareRun := func(ctx context.Context, argv []string, dir string) (string, error) {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Env = bare
		cmd.Dir = dir
		out, err := cmd.Output()
		return string(out), err
	}
	start := func(args ...string) {
		t.Helper()
		if _, err := bareRun(ctx, append([]string{tmux, "-S", sock, "-f", "/dev/null"}, args...), ""); err != nil {
			t.Fatalf("tmux %v: %v", args, err)
		}
	}
	start("new-session", "-d", "-s", "probe", "-n", "one", "sleep 60")
	t.Cleanup(func() { exec.Command(tmux, "-S", sock, "kill-server").Run() })
	start("new-window", "-d", "-t", "probe", "-n", "two", "sleep 60")
	ids, err := bareRun(ctx, []string{tmux, "-S", sock, "list-panes", "-s", "-t", "probe", "-F", "#{pane_id}"}, "")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Fields(ids)
	if len(want) != 2 {
		t.Fatalf("the probe server has panes %q, want two", want)
	}
	panes, err := terminals.TmuxPanes(ctx, bareRun, sock, "probe")
	if err != nil {
		t.Fatal(err)
	}
	if len(panes) != len(want) {
		t.Fatalf("read panes %q, want %q", panes, want)
	}
	for _, id := range want {
		parts := strings.Split(panes[id], "\t")
		if len(parts) != 2 || parts[1] != "sleep" {
			t.Fatalf("pane %s reads %q, want its pid and sleep", id, panes[id])
		}
		if pid, err := strconv.Atoi(parts[0]); err != nil || pid <= 0 {
			t.Fatalf("pane %s has no pid in %q", id, panes[id])
		}
	}
}

// A tmux pane always takes the name as its title. The window, which is the tab tmux shows, takes
// it only when no other walkie session has a pane in it, so a shared window keeps its name.
func TestTmuxRenameSetsThePaneTitleAndSparesSharedWindows(t *testing.T) {
	own := terminals.PaneRecord{Backend: "tmux", Pane: "%4", Socket: "/tmp/tmux-501/default"}
	other := terminals.PaneRecord{Backend: "tmux", Pane: "%5", Socket: "/tmp/tmux-501/default"}
	cases := []struct {
		name       string
		panes      string
		wantWindow bool
	}{
		{"a lone pane", "%4\n", true},
		{"next to a plain shell", "%4\n%9\n", true},
		{"next to another session's pane", "%4\n%5\n", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			run := &cannedRun{answer: func(argv []string) (string, error) {
				if slices.Contains(argv, "list-panes") {
					return c.panes, nil
				}
				return "", nil
			}}
			if err := terminals.RenameTab(context.Background(), run.run, own, "#4 ouranos", []terminals.PaneRecord{other}); err != nil {
				t.Fatalf("rename: %v", err)
			}
			title := []string{"tmux", "-u", "-S", "/tmp/tmux-501/default", "select-pane", "-t", "%4", "-T", "#4 ouranos"}
			if !slices.ContainsFunc(run.calls, func(a []string) bool { return slices.Equal(a, title) }) {
				t.Fatalf("calls %q, want the pane title %q", run.calls, title)
			}
			window := []string{"tmux", "-u", "-S", "/tmp/tmux-501/default", "rename-window", "-t", "%4", "--", "#4 ouranos"}
			renamed := slices.ContainsFunc(run.calls, func(a []string) bool { return slices.Equal(a, window) })
			if renamed != c.wantWindow {
				t.Fatalf("window renamed %v, want %v: %q", renamed, c.wantWindow, run.calls)
			}
		})
	}
}

// With no socket recorded, every tmux call goes to the default server.
func TestTmuxRenameWithNoSocketUsesTheDefaultServer(t *testing.T) {
	run := &cannedRun{answer: func([]string) (string, error) { return "%4\n", nil }}
	if err := terminals.RenameTab(context.Background(), run.run, terminals.PaneRecord{Backend: "tmux", Pane: "%4"}, "lucida", nil); err != nil {
		t.Fatalf("rename: %v", err)
	}
	for _, c := range run.calls {
		if slices.Contains(c, "-S") {
			t.Fatalf("call %q names a socket", c)
		}
	}
	if last := run.calls[len(run.calls)-1]; !slices.Equal(last, []string{"tmux", "-u", "rename-window", "-t", "%4", "--", "lucida"}) {
		t.Fatalf("last call %q", last)
	}
}

// cannedRun answers herdr CLI calls from a table and records what it was asked, so a test can
// prove the exact arguments a backend passes and that nothing is retried.
type cannedRun struct {
	calls  [][]string
	answer func(argv []string) (string, error)
}

func (c *cannedRun) run(_ context.Context, argv []string, _ string) (string, error) {
	c.calls = append(c.calls, argv)
	return c.answer(argv)
}

// argIs says whether argv holds this exact word, so a test names the subcommand it expects.
func argIs(argv []string, word string) bool {
	for _, a := range argv {
		if a == word {
			return true
		}
	}
	return false
}

// hasArg says whether argv holds this exact argument.
func hasArg(argv []string, want string) bool {
	for _, a := range argv {
		if a == want {
			return true
		}
	}
	return false
}
