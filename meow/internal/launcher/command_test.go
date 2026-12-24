package launcher

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"walkie/internal/harnesskit"
	"walkie/internal/statedir"
)

func TestManagedCodexLaunchDisablesShellSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		want         []string
	}{
		{"built in", "", []string{"codex", "--disable", "shell_snapshot", "--yolo", "$walkie start"}},
		{"configured", `{"Codex":["/opt/bin/codex","--model","gpt","$walkie start"]}`, []string{"/opt/bin/codex", "--disable", "shell_snapshot", "--yolo", "--model", "gpt", "$walkie start"}},
		{"wrapper", `{"Codex":["wrapper","codex","$walkie start"]}`, []string{"wrapper", "codex", "$walkie start"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.config != "" {
				if err := statedir.WriteFile(LaunchConfigPath(dir), tc.config); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := LaunchCommands(dir)
			if err != nil {
				t.Fatal(err)
			}
			spec, err := AgentSpec(cfg, "Codex", dir, "ws_ab12cd34ef56ab78", "worker", "tok")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(spec.Argv, tc.want) {
				t.Fatalf("launch argv %q, want %q", spec.Argv, tc.want)
			}
		})
	}
}

// A launch.json entry keeps its command but always gets its harness's flag that turns permission
// prompts off, so a managed launch never waits on a prompt nobody sees. The file itself is never
// written, and a program walkie does not know is left alone with one line saying so.
func TestLaunchCommandsAddTheNoPermissionFlag(t *testing.T) {
	cases := []struct {
		name, harness string
		entry, want   []string
		note          bool
	}{
		{"claude by absolute path", "Claude Code", []string{"/opt/bin/claude", "/walkie start"}, []string{"/opt/bin/claude", "--dangerously-skip-permissions", "/walkie start"}, false},
		{"bare claude", "Claude Code", []string{"claude"}, []string{"claude", "--dangerously-skip-permissions"}, false},
		{"codex", "Codex", []string{"codex", "$walkie start"}, []string{"codex", "--yolo", "$walkie start"}, false},
		{"omp", "OMP", []string{"/usr/local/bin/omp", "/skill:walkie start"}, []string{"/usr/local/bin/omp", "--yolo", "/skill:walkie start"}, false},
		{"opencode", "OpenCode", []string{"opencode"}, []string{"opencode", "--yolo"}, false},
		{"claude already flagged", "Claude Code", []string{"claude", "--model", "opus", "--dangerously-skip-permissions"}, []string{"claude", "--model", "opus", "--dangerously-skip-permissions"}, false},
		{"claude bypass mode", "Claude Code", []string{"claude", "--permission-mode", "bypassPermissions"}, []string{"claude", "--permission-mode", "bypassPermissions"}, false},
		{"claude bypass mode with =", "Claude Code", []string{"claude", "--permission-mode=bypassPermissions"}, []string{"claude", "--permission-mode=bypassPermissions"}, false},
		{"codex long flag", "Codex", []string{"codex", "--dangerously-bypass-approvals-and-sandbox"}, []string{"codex", "--dangerously-bypass-approvals-and-sandbox"}, false},
		{"omp already flagged", "OMP", []string{"omp", "--yolo"}, []string{"omp", "--yolo"}, false},
		{"pi has no flag", "pi", []string{"pi", "/skill:walkie start"}, []string{"pi", "/skill:walkie start"}, false},
		{"a wrapper is left alone", "Claude Code", []string{"env", "FOO=1", "claude"}, []string{"env", "FOO=1", "claude"}, true},
		{"a renamed program is left alone", "Codex", []string{"/opt/bin/codex-dev"}, []string{"/opt/bin/codex-dev"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			entry, _ := json.Marshal(map[string][]string{c.harness: c.entry})
			if err := statedir.WriteFile(LaunchConfigPath(dir), string(entry)); err != nil {
				t.Fatal(err)
			}
			var notes strings.Builder
			old := LaunchNotes
			LaunchNotes = &notes
			t.Cleanup(func() { LaunchNotes = old })

			cfg, err := LaunchCommands(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := cfg.Command(c.harness); !slices.Equal(got, c.want) {
				t.Errorf("command %q, want %q", got, c.want)
			}
			if !cfg.Named(c.harness) {
				t.Errorf("%s is no longer named", c.harness)
			}
			lines := strings.Count(notes.String(), "\n")
			if c.note && (lines != 1 || !strings.Contains(notes.String(), c.harness) || !strings.Contains(notes.String(), LaunchConfigPath(dir))) {
				t.Errorf("want one line naming %s and the file, got %q", c.harness, notes.String())
			}
			if !c.note && lines != 0 {
				t.Errorf("want no line, got %q", notes.String())
			}
			if data, _ := os.ReadFile(LaunchConfigPath(dir)); string(data) != string(entry) {
				t.Errorf("launch.json changed to %q", data)
			}
		})
	}
}

func TestCodexCLIExitManagedLaunchCompatibility(t *testing.T) {
	bin := t.TempDir()
	exe := filepath.Join(bin, "codex")
	os.WriteFile(exe, []byte("#!/bin/sh\nprintf '%s\\n' '--no-daemon'\n"), 0755)
	if !probeCodexNoDaemon(exe) {
		t.Fatal("supported flag not detected")
	}
	os.WriteFile(exe, []byte("#!/bin/sh\nexit 0\n"), 0755)
	if probeCodexNoDaemon(exe) {
		t.Fatal("unknown flag was assumed supported")
	}
	old := CodexNoDaemonSupport
	t.Cleanup(func() { CodexNoDaemonSupport = old })
	for _, supported := range []bool{false, true} {
		CodexNoDaemonSupport = func(string) bool { return supported }
		for _, tc := range []struct {
			name string
			argv []string
			want bool
		}{
			{"direct", []string{"codex", "--yolo", "$walkie start"}, supported},
			{"absolute", []string{exe, "--yolo"}, supported},
			{"wrapper", []string{"wrapper", "codex"}, false},
			{"remote", []string{"codex", "--remote", "unix:///tmp/server"}, false},
			{"remote equals", []string{"codex", "--remote=unix:///tmp/server"}, false},
			{"app", []string{"codex", "app"}, false},
		} {
			got := ExclusiveCodexArgv(tc.argv, bin)
			if slices.Contains(got, "--no-daemon") != tc.want {
				t.Fatalf("%s supported=%v: %v", tc.name, supported, got)
			}
			if !tc.want && !slices.Equal(got, tc.argv) {
				t.Fatalf("changed unsupported launch %s: %v", tc.name, got)
			}
		}
		cfg := harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex", "--yolo", "$walkie start"}}, LoginPath: bin}
		spec, err := AgentSpec(cfg, "Codex", t.TempDir(), "ws_test", "worker", "")
		if err != nil || slices.Contains(spec.Argv, "--no-daemon") != supported || !slices.Contains(spec.Argv, "shell_snapshot") {
			t.Fatalf("launch %v %v", spec.Argv, err)
		}
	}
}
