package upkeep

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/clienv"
)

// noAgent clears every variable that makes this shell look like an agent's.
func noAgent(t *testing.T) {
	t.Helper()
	for _, name := range []string{"WALKIE_HARNESS", "WALKIE_ROLE", "CODEX_THREAD_ID", "PI_SESSION_ID", "CLAUDECODE"} {
		t.Setenv(name, "")
	}
}

func TestShellSwitch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		env   string // one variable an agent's shell has
		pipe  bool   // stdin is not a terminal
		was   bool
		args  []string
		typed string
		code  int
		on    bool
	}{
		{name: "yes in a terminal", args: []string{"on"}, typed: "y\n", on: true},
		{name: "a long yes", args: []string{"on"}, typed: "Yes\n", on: true},
		{name: "no", args: []string{"on"}, typed: "n\n"},
		{name: "an empty answer", args: []string{"on"}, typed: "\n"},
		{name: "another word", args: []string{"on"}, typed: "yeah\n"},
		{name: "a closed stdin", args: []string{"on"}, code: 1},
		{name: "a y with no line end", args: []string{"on"}, typed: "y", code: 1},
		{name: "yes from a pipe", args: []string{"on"}, typed: "y\n", pipe: true, code: 1},
		{name: "Claude Code", env: "CLAUDECODE", args: []string{"on"}, typed: "y\n", code: 1},
		{name: "Codex", env: "CODEX_THREAD_ID", args: []string{"on"}, typed: "y\n", code: 1},
		{name: "OMP or pi", env: "PI_SESSION_ID", args: []string{"on"}, typed: "y\n", code: 1},
		{name: "a named harness", env: "WALKIE_HARNESS", args: []string{"on"}, typed: "y\n", code: 1},
		{name: "a launched agent", env: "WALKIE_ROLE", args: []string{"on"}, typed: "y\n", code: 1},
		{name: "on stays on with no question", was: true, args: []string{"on"}, on: true},
		{name: "off", was: true, args: []string{"off"}},
		{name: "off twice", args: []string{"off"}},
		{name: "off by an agent through a pipe", env: "CLAUDECODE", pipe: true, was: true, args: []string{"off"}},
		{name: "the state", was: true, on: true},
		{name: "an unknown word", was: true, args: []string{"maybe"}, code: 2, on: true},
		{name: "too many words", args: []string{"on", "now"}, typed: "y\n", code: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noAgent(t)
			if tc.env != "" {
				t.Setenv(tc.env, "worker")
			}
			var out, errOut bytes.Buffer
			c := &clienv.Env{Dir: t.TempDir(), In: strings.NewReader(tc.typed), Out: &out, Err: &errOut}
			if tc.was {
				if err := os.WriteFile(filepath.Join(c.Dir, "shell-on"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			code := shellSwitch{c, func(io.Reader) bool { return !tc.pipe }}.run(tc.args)
			if code != tc.code || ShellOn(c.Dir) != tc.on {
				t.Fatalf("exit %d and on=%v, want exit %d and on=%v\n%s%s", code, ShellOn(c.Dir), tc.code, tc.on, out.String(), errOut.String())
			}
			state := "off\n"
			if tc.on {
				state = "on\n"
			}
			if code == 0 && !strings.HasSuffix(out.String(), state) {
				t.Fatalf("it says %q, want the state %q", out.String(), state)
			}
			if code != 0 && errOut.Len() == 0 {
				t.Fatal("a refusal that says nothing")
			}
		})
	}
}

// The real check of stdin, for what an agent's tool gives a command.
func TestShellSwitchNeedsATerminal(t *testing.T) {
	noAgent(t)
	file := filepath.Join(t.TempDir(), "answers")
	if err := os.WriteFile(file, []byte("y\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, os.DevNull} {
		in, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		c := &clienv.Env{Dir: t.TempDir(), In: in, Out: io.Discard, Err: io.Discard}
		if code := ShellSwitch(c, []string{"on"}); code != 1 || ShellOn(c.Dir) {
			t.Errorf("%s: exit %d and on=%v, want a refusal", path, code, ShellOn(c.Dir))
		}
	}
}

// A mark the daemon cannot trust is no permission.
func TestShellOnReadsDoubtAsOff(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if ShellOn(filepath.Join(dir, "gone")) {
		t.Error("on with no state folder")
	}
	if err := os.Mkdir(filepath.Join(dir, "shell-on"), 0o700); err != nil {
		t.Fatal(err)
	}
	if ShellOn(dir) {
		t.Error("on for a folder in the place of the mark")
	}
}
