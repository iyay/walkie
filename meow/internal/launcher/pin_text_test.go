package launcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/statedir"
)

func TestPinTextShape(t *testing.T) {
	got := PinText(5, "", "OpenCode", "skills", "Rex", "~/code/…/walkie", "main", "beam-free · max")
	want := "[rex] skills\n\n" +
		"- *Session ID:* #5\n" +
		"- *Coding Agent:* OpenCode\n" +
		"- *Runs in:* Rex\n" +
		"- *Repository:* skills\n" +
		"- *Dir:* `~/code/…/walkie`\n" +
		"- *Branch:* `main`\n" +
		"- *Model:* beam-free\n\n" +
		"Reply here to give orders.\n" +
		"Send `?` for status, `/resume` to wake a paused session, or `/help` for every command."
	if got != want {
		t.Fatalf("pin text is %q, want %q", got, want)
	}
	// The effort a harness reports is not reliable, so no pin shows it. A bare model and
	// unknown come through as they are.
	for model, want := range map[string]string{"opus": "opus", "unknown": "unknown", "opus · max · fast": "opus"} {
		if got := PinText(5, "", "OpenCode", "skills", "unknown", "~", "main", model); !strings.Contains(got, "\n- *Model:* "+want+"\n\n") {
			t.Errorf("model %q pinned as %q, want %q", model, got, want)
		}
	}
	// The first line tags the place in lower case, with a dot before app.
	for where, tag := range map[string]string{
		"Rex": "rex", "Terminal": "terminal.app", "tmux": "tmux", "Herdr app": "herdr.app",
		"herdr": "herdr", "Codex app": "codex.app", "Claude app": "claude.app",
		"ghostty": "ghostty", "WezTerm": "wezterm", "unknown": "unknown",
	} {
		if got := PinText(5, "", "OpenCode", "skills", where, "~", "main", "opus"); !strings.HasPrefix(got, "["+tag+"] skills\n\n") {
			t.Errorf("%s pinned first line %q, want [%s] skills", where, strings.SplitN(got, "\n", 2)[0], tag)
		}
	}
	// The old help line of the daemon's fallback pin must not come back here.
	if strings.Contains(got, "Reply in this group") {
		t.Fatalf("pin text holds the old help line: %q", got)
	}
}

// A worker pin shows no harness, since the group icon does. The group name already holds the
// session number, so the first line is the project and where the agent runs.
func TestWorkerPinTextShape(t *testing.T) {
	got := WorkerPinText(7, "", "skills", "Claude app", "~/code/…/walkie", "main", "opus · max")
	want := "[claude.app] skills\n\n" +
		"- *Session ID:* #7\n" +
		"- *Runs in:* Claude app\n" +
		"- *Workspace:* skills\n" +
		"- *Dir:* `~/code/…/walkie`\n" +
		"- *Branch:* `main`\n" +
		"- *Model:* opus\n\n" +
		"Reply here to give orders.\n" +
		"Send `?` for status, `/resume` to wake a paused session, or `/help` for every command."
	if got != want {
		t.Fatalf("worker pin text is %q, want %q", got, want)
	}
	// The dispatcher pin in the Announcement has the same lines, but its first line names the
	// dispatcher and its number, and it has no Branch line, since a dispatcher works on no branch.
	got = DispatcherPinText(4, "", "blog", "Rex", "~/code/blog", "opus · max")
	want = "[rex] dispatcher #4\n\n" +
		"- *Session ID:* #4\n" +
		"- *Runs in:* Rex\n" +
		"- *Workspace:* blog\n" +
		"- *Dir:* `~/code/blog`\n" +
		"- *Model:* opus\n\n" +
		"Reply here to give orders.\n" + PinLastLine
	if got != want {
		t.Fatalf("dispatcher pin text is %q, want %q", got, want)
	}
	for place := range pinTags {
		worker := strings.SplitN(WorkerPinText(4, "", "blog", place, "~", "main", "opus"), "]", 2)[0]
		if first := strings.SplitN(DispatcherPinText(4, "", "blog", place, "~", "opus"), "\n", 2)[0]; first != worker+"] dispatcher #4" {
			t.Errorf("%s dispatcher first line %q, worker tag %q", place, first, worker)
		}
	}
}

// Each pin shows the session's name after its number. With no name, or a name that would
// break the pin layout, the line holds only the number, as it did before names.
func TestPinSessionIDShowsName(t *testing.T) {
	builders := map[string]func(name string) string{
		"PinText": func(name string) string {
			return PinText(4, name, "OpenCode", "skills", "Rex", "~", "main", "opus")
		},
		"WorkerPinText": func(name string) string {
			return WorkerPinText(4, name, "skills", "Rex", "~", "main", "opus")
		},
		"DispatcherPinText": func(name string) string {
			return DispatcherPinText(4, name, "skills", "Rex", "~", "opus")
		},
	}
	for builder, build := range builders {
		for name, want := range map[string]string{
			"aether": "\n- *Session ID:* #4 aether\n",
			"":       "\n- *Session ID:* #4\n",
			"  ":     "\n- *Session ID:* #4\n",
			"a\nb":   "\n- *Session ID:* #4\n",
		} {
			if got := build(name); !strings.Contains(got, want) {
				t.Errorf("%s with name %q is %q, want it to hold %q", builder, name, got, want)
			}
		}
	}
}

func TestPinDir(t *testing.T) {
	home := "/Users/user"
	for _, tc := range []struct{ path, want string }{
		{"/Users/user/code/skills/walkie", "~/code/…/walkie"},
		{"/opt/work/acme/api", "/opt/…/api"},
		{"/Users/user/code/skills", "~/code/skills"},
		{"/Users/user", "~"},
		{"/", "/"},
		{"/opt/api", "/opt/api"},
		// A folder whose name only starts with the home path is not under home.
		{"/Users/userx/a/b/c", "/Users/…/c"},
		{"", "unknown"},
	} {
		if got := PinDir(tc.path, home); got != tc.want {
			t.Errorf("PinDir(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
	if got := PinDir("/a/b/c", ""); got != "/a/…/c" {
		t.Errorf("with no home: %q, want /a/…/c", got)
	}
	// HOME may end in a slash; it still names the home folder.
	if got := PinDir("/Users/user/code/skills/walkie", "/Users/user/"); got != "~/code/…/walkie" {
		t.Errorf("with a trailing slash on home: %q", got)
	}
	// The server refuses a pin with control characters, so a folder name must not carry one.
	if got := PinDir("/a/b/x\ty\nz", home); got != "/a/…/x?y?z" {
		t.Errorf("control characters: %q, want /a/…/x?y?z", got)
	}
}

// The pin names where the agent runs: the value the start saved wins, then the app it started
// in, then the terminal of its pane. Anything walkie cannot read or does not know says unknown,
// so the pin never guesses.
func TestRunsIn(t *testing.T) {
	for _, tc := range []struct{ name, native, pane, want string }{
		{"Claude app", `{"bundle_id":"com.anthropic.claudefordesktop","path":"/Applications/Claude.app"}`, `{"backend":"rex","pane":"block:1"}`, "Claude app"},
		{"Codex app", `{"bundle_id":"com.openai.codex","path":"/Applications/Codex.app"}`, "", "Codex app"},
		{"an app walkie does not know", `{"bundle_id":"com.example.other","path":"/Applications/Other.app"}`, "", "unknown"},
		{"an unreadable app file", "not json", "", "unknown"},
		{"Rex", "", `{"backend":"rex","pane":"block:1"}`, "Rex"},
		{"herdr", "", `{"backend":"herdr","pane":"p1"}`, "herdr"},
		{"Herdr app", "", `{"backend":"herdr-app","pane":"t1"}`, "Herdr app"},
		{"tmux", "", `{"backend":"tmux","pane":"%1"}`, "tmux"},
		{"Terminal", "", `{"term_program":"Apple_Terminal"}`, "Terminal"},
		{"another terminal", "", `{"term_program":"ghostty"}`, "ghostty"},
		{"a terminal name with a control character", "", `{"term_program":"iTerm\u001b.app"}`, "iTerm.app"},
		{"a terminal name with a Unicode line break", "", `{"term_program":"iTerm\u2028.app\u2029"}`, "iTerm.app"},
		{"a pane with nothing", "", `{}`, "unknown"},
		{"an empty folder", "", "", "unknown"},
		{"the value the start saved", `{"bundle_id":"com.openai.codex","path":"/Applications/Codex.app"}`, `{"backend":"rex","pane":"block:1"}`, "Claude app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := filepath.Join(t.TempDir(), "sessions", "1")
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.native != "" {
				statedir.WriteFile(filepath.Join(d, "native-app"), tc.native+"\n")
			}
			if tc.pane != "" {
				statedir.WriteFile(filepath.Join(d, "pane"), tc.pane+"\n")
			}
			if tc.name == "the value the start saved" {
				statedir.WriteFile(filepath.Join(d, "runs-in"), "Claude app\n")
			}
			if got := RunsIn(d); got != tc.want {
				t.Fatalf("RunsIn = %q, want %q", got, tc.want)
			}
		})
	}
}
