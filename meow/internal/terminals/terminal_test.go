package terminals

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"walkie/internal/workspaces"
)

// fakeTerm is a terminal backend an ownership test drives directly: it counts what it was
// asked to do and answers with the facts the real backends report.
type fakeTerm struct {
	name        string
	ensured     int
	launched    []LaunchSpec
	container   string
	ready       bool
	unsupported bool
	uncertain   bool
	foreign     bool
}

func (f *fakeTerm) Name() string { return f.name }

func (f *fakeTerm) Ensure(_ context.Context, place workspaces.TerminalPlace) (workspaces.TerminalPlace, error) {
	if f.unsupported {
		return workspaces.TerminalPlace{}, ErrUnsupported
	}
	if f.foreign {
		return workspaces.TerminalPlace{}, ErrForeign
	}
	f.ensured++
	place.Backend = f.name
	place.Container = f.container
	return place, nil
}

func (f *fakeTerm) Launch(_ context.Context, place workspaces.TerminalPlace, spec LaunchSpec) (LaunchResult, error) {
	f.launched = append(f.launched, spec)
	if f.uncertain {
		return LaunchResult{Container: place.Container, State: LaunchUncertain}, ErrUncertain
	}
	return LaunchResult{Container: place.Container, Terminal: "pane-1", PID: 4242, State: LaunchStarted}, nil
}

func (f *fakeTerm) Ready(_ context.Context, _ workspaces.TerminalPlace, _ string) (bool, error) {
	return f.ready, nil
}

func TestTerminalOwnershipContract(t *testing.T) {
	const workspaceID = "ws_ab12cd34ef56ab78"

	t.Run("the record survives a restart", func(t *testing.T) {
		state := t.TempDir()
		place := workspaces.TerminalPlace{Workspace: workspaceID, Backend: "tmux", Container: "walkie-ab12cd34"}
		if err := SavePlaceIn(state, place); err != nil {
			t.Fatalf("save: %v", err)
		}
		// A new daemon reads the same file the old one wrote.
		back, err := LoadPlaceIn(state, workspaceID)
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if back.Workspace != place.Workspace || back.Backend != place.Backend || back.Container != place.Container {
			t.Fatalf("record %+v, want %+v", back, place)
		}
		if back.Created.IsZero() {
			t.Fatalf("record has no creation time")
		}
	})

	t.Run("a broken record is refused", func(t *testing.T) {
		state := t.TempDir()
		good := workspaces.TerminalPlace{Workspace: workspaceID, Backend: "tmux", Container: "walkie-ab12cd34"}
		for name, bad := range map[string]workspaces.TerminalPlace{
			"bad workspace id":  {Workspace: "../../etc", Backend: "tmux", Container: "walkie"},
			"unknown backend":   {Workspace: workspaceID, Backend: "screen", Container: "walkie"},
			"empty container":   {Workspace: workspaceID, Backend: "tmux"},
			"path in container": {Workspace: workspaceID, Backend: "tmux", Container: "../../bin/sh"},
			"dot dot":           {Workspace: workspaceID, Backend: "tmux", Container: ".."},
			"newline":           {Workspace: workspaceID, Backend: "tmux", Container: "walkie\nx"},
			"leading dash":      {Workspace: workspaceID, Backend: "tmux", Container: "-rf"},
		} {
			if err := SavePlaceIn(state, bad); err == nil {
				t.Fatalf("%s was accepted: %+v", name, bad)
			}
		}
		if err := SavePlaceIn(state, good); err != nil {
			t.Fatalf("good record refused: %v", err)
		}
		path, err := PlacePathIn(state, workspaceID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{not json"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadPlaceIn(state, workspaceID); err == nil {
			t.Fatal("a corrupt record loaded")
		}
	})

	t.Run("a container belongs to one workspace", func(t *testing.T) {
		other := workspaces.TerminalPlace{Workspace: "ws_cd34ef56ab78cd90", Backend: "tmux", Container: "walkie-other"}
		if err := OwnedPlace(other, workspaceID); !errors.Is(err, ErrForeign) {
			t.Fatalf("foreign place: %v", err)
		}
		own := workspaces.TerminalPlace{Workspace: workspaceID, Backend: "tmux", Container: "walkie-ab12cd34"}
		if err := OwnedPlace(own, workspaceID); err != nil {
			t.Fatalf("own place refused: %v", err)
		}
	})

	t.Run("a backend this machine lacks is unsupported", func(t *testing.T) {
		if _, err := BackendFor("nope", nil); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("unknown backend: %v", err)
		}
		// The message names the recorded backend, so a user can see which one is missing.
		_, err := BackendFor("nope", nil)
		if !strings.Contains(err.Error(), "nope") {
			t.Fatalf("error does not name the backend: %v", err)
		}
	})

	t.Run("an uncertain launch is not a success", func(t *testing.T) {
		f := &fakeTerm{name: "tmux", container: "walkie-ab12cd34", uncertain: true}
		place := workspaces.TerminalPlace{Workspace: workspaceID, Backend: "tmux", Container: "walkie-ab12cd34"}
		res, err := f.Launch(context.Background(), place, LaunchSpec{Argv: []string{"sleep", "5"}})
		if !errors.Is(err, ErrUncertain) {
			t.Fatalf("uncertain launch: %v", err)
		}
		if res.State != LaunchUncertain || res.Terminal != "" {
			t.Fatalf("uncertain result %+v", res)
		}
	})

	t.Run("readiness is its own state", func(t *testing.T) {
		f := &fakeTerm{name: "tmux", container: "walkie-ab12cd34"}
		place := workspaces.TerminalPlace{Workspace: workspaceID, Backend: "tmux", Container: "walkie-ab12cd34"}
		res, err := f.Launch(context.Background(), place, LaunchSpec{Argv: []string{"sleep", "5"}})
		if err != nil {
			t.Fatal(err)
		}
		if res.State != LaunchStarted || res.PID == 0 {
			t.Fatalf("launch result %+v", res)
		}
		// A started process is not a ready agent: registration is decided by the harness, later.
		if ready, err := f.Ready(context.Background(), place, res.Terminal); err != nil || ready {
			t.Fatalf("not-yet-ready backend: %v %v", ready, err)
		}
		f.ready = true
		if ready, err := f.Ready(context.Background(), place, res.Terminal); err != nil || !ready {
			t.Fatalf("ready backend: %v %v", ready, err)
		}
	})

	t.Run("a replay reuses the container", func(t *testing.T) {
		f := &fakeTerm{name: "tmux", container: "walkie-ab12cd34"}
		place := workspaces.TerminalPlace{Workspace: workspaceID, Backend: "tmux"}
		var last workspaces.TerminalPlace
		for range 5 {
			got, err := f.Ensure(context.Background(), place)
			if err != nil {
				t.Fatal(err)
			}
			last = got
		}
		if f.ensured != 5 {
			t.Fatalf("ensure calls %d", f.ensured)
		}
		if last.Container != "walkie-ab12cd34" || last.Workspace != workspaceID {
			t.Fatalf("place after replay %+v", last)
		}
	})

	t.Run("arguments stay literal", func(t *testing.T) {
		argv := []string{"printf", "%s\n", "two words", "it's", `say "hi"`, "$HOME", "`id`", "a;rm -rf /", "back\\slash", "猫 café", ""}
		line := ShellLine(argv)
		out, err := exec.Command("/bin/sh", "-c", line).Output()
		if err != nil {
			t.Fatalf("/bin/sh: %v\nline: %s", err, line)
		}
		got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		want := argv[2:]
		if len(got) != len(want) {
			t.Fatalf("got %q, want %q", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("argument %d = %q, want %q (line %s)", i, got[i], want[i], line)
			}
		}
	})
}

// The place file is only written whole and only under the state folder.
func TestTerminalPlaceFileIsAtomic(t *testing.T) {
	const workspaceID = "ws_ab12cd34ef56ab78"
	state := t.TempDir()
	place := workspaces.TerminalPlace{Workspace: workspaceID, Backend: "tmux", Container: "walkie-ab12cd34"}
	if err := SavePlaceIn(state, place); err != nil {
		t.Fatal(err)
	}
	path, err := PlacePathIn(state, workspaceID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".tmp-999", []byte("{half"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPlaceIn(state, workspaceID); err != nil {
		t.Fatalf("a temp file broke the record: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the record is not one file of its own: %v", err)
	}
}

func TestOsTermRunWaitDelay(t *testing.T) {
	t.Run("a child that keeps stdout open does not hold the call past its timeout", func(t *testing.T) {
		const limit, delay = 500 * time.Millisecond, 100 * time.Millisecond
		script := childHoldingStdout(t)
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		start := time.Now()
		out, err := osTermRunWithin(ctx, []string{script}, "", delay)
		if took := time.Since(start); took > limit+delay+time.Second {
			t.Fatalf("call took %v, want under %v", took, limit+delay+time.Second)
		}
		if err != nil {
			t.Fatalf("err = %v, want nil: the helper exited clean", err)
		}
		if strings.TrimSpace(out) != "done" {
			t.Fatalf("out = %q, want done", out)
		}
	})
	t.Run("a command with no child returns its output", func(t *testing.T) {
		out, err := OsTermRun(context.Background(), []string{"sh", "-c", "echo plain"}, "")
		if err != nil || strings.TrimSpace(out) != "plain" {
			t.Fatalf("out = %q, err = %v, want plain and nil", out, err)
		}
	})
}

// childHoldingStdout writes a script that prints "done", starts a sleeper that keeps stdout open,
// and exits clean. The sleeper is killed when the test ends so nothing is left running.
func childHoldingStdout(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	script := filepath.Join(dir, "helper.sh")
	body := "#!/bin/sh\necho done\nsleep 10 &\necho $! > " + pidFile + "\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		var pid int
		if _, err := fmt.Sscanf(string(raw), "%d", &pid); err == nil && pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return script
}
