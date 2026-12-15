package app

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/lifecycle"
	"walkie/internal/permission"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/watching"
	"walkie/internal/wire"
)

// hookCase is one walkie hook, a state folder where it has something to do, and its input with
// pad put in a field the hook does not read.
type hookCase struct {
	name    string
	fixture func(t *testing.T) string
	payload func(pad string) string
	run     func(c *clienv.Env) int
}

// hookCases are the hooks that read Claude Code's input. Claude Code puts the whole last reply
// or the whole tool input in it, so a field the hook skips can be very long.
func hookCases(t *testing.T) []hookCase {
	t.Helper()
	// The ask guard needs a watcher that runs, and the new-session hook needs to run below the
	// harness that owns the session.
	old := platform.ProcessCommand
	platform.ProcessCommand = func(pid int) string { return "walkie watch 1" }
	t.Cleanup(func() { platform.ProcessCommand = old })
	underHarness(t, nil)
	watchedFixture := func(t *testing.T) string {
		_, dir := guardFixture(t, 1, "c-9")
		if err := statedir.WriteFile(filepath.Join(dir, "sessions", "1", "watch.pid"), "4242\n"); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	return []hookCase{
		{"stop guard", func(t *testing.T) string {
			c, dir := guardFixture(t, 3, "c-3")
			if err := watching.WriteLease(&c.Env, 3); err != nil {
				t.Fatal(err)
			}
			writeOpenEntries(t, c, 3, []openEntry{{longOrder, delivery.AdmissionConfirmed}})
			return dir
		}, func(pad string) string {
			return `{"session_id":"c-3","hook_event_name":"Stop","last_assistant_message":"` + pad + `"}`
		}, func(c *clienv.Env) int { return watching.WatchGuard(c, c.In) }},
		{"channel hint", func(t *testing.T) string {
			_, dir := guardFixture(t, 3, "c-3")
			return dir
		}, func(pad string) string {
			return `{"session_id":"c-3","prompt":"<task-notification>done</task-notification>` + pad + `"}`
		}, func(c *clienv.Env) int { return watching.ChannelHint(c, c.In) }},
		{"resume hint", func(t *testing.T) string {
			_, dir := guardFixture(t, 3, "c-3")
			return dir
		}, func(pad string) string {
			return `{"session_id":"c-3","source":"resume","transcript_path":"` + pad + `"}`
		}, func(c *clienv.Env) int { return watching.ResumeHint(c, c.In) }},
		{"ask guard", watchedFixture, func(pad string) string {
			return `{"session_id":"c-9","tool_name":"AskUserQuestion","tool_input":{"questions":"` + pad + `"}}`
		}, func(c *clienv.Env) int { return lifecycle.AskGuard(c, c.In) }},
		{"skill seen", func(t *testing.T) string {
			_, dir := guardFixture(t, 1, "c-9")
			return dir
		}, func(pad string) string {
			return `{"session_id":"c-9","tool_name":"Skill","tool_input":{"skill":"acta:shape","args":"` + pad + `"}}`
		}, func(c *clienv.Env) int { return lifecycle.SkillSeen(c, c.In) }},
		{"new session", func(t *testing.T) string {
			dir := t.TempDir()
			newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
			return dir
		}, func(pad string) string {
			return `{"session_id":"new-1","source":"clear","transcript_path":"` + pad + `"}`
		}, func(c *clienv.Env) int { return watching.NewSession(c, c.In) }},
	}
}

// runHook feeds payload to a hook in dir and returns its exit code, its output and the files
// it wrote, changed or removed in dir. The fixture's own files are left out, since they carry
// the time they were made.
func runHook(t *testing.T, h hookCase, dir, payload string) (int, string, map[string]string) {
	t.Helper()
	before := folderFiles(dir)
	var out strings.Builder
	c := &clienv.Env{Dir: dir, In: strings.NewReader(payload), Out: &out, Err: &out}
	code := h.run(c)
	written := map[string]string{}
	after := folderFiles(dir)
	for name, data := range after {
		if old, ok := before[name]; !ok || old != data {
			written[name] = data
		}
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			written[name] = "(removed)"
		}
	}
	return code, out.String(), written
}

// folderFiles maps each file under dir to what it holds.
func folderFiles(dir string) map[string]string {
	files := map[string]string{}
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		data, _ := os.ReadFile(path)
		rel, _ := filepath.Rel(dir, path)
		files[rel] = string(data)
		return nil
	})
	return files
}

// A hook decides the same when a field it does not read is long. For the stop guard this is
// BUG-0157: a long last reply let the stop through while an order was still owed.
func TestHookDecidesTheSameWithALongUnreadField(t *testing.T) {
	pad := strings.Repeat("a", 200<<10)
	for _, h := range hookCases(t) {
		t.Run(h.name, func(t *testing.T) {
			code, out, files := runHook(t, h, h.fixture(t), h.payload(""))
			if out == "" && h.name != "skill seen" {
				t.Fatalf("the short input printed nothing, so the case shows nothing")
			}
			longCode, longOut, longFiles := runHook(t, h, h.fixture(t), h.payload(pad))
			if longCode != code || longOut != out {
				t.Fatalf("long input gave exit %d and %q, want exit %d and %q", longCode, longOut, code, out)
			}
			if len(longFiles) != len(files) {
				t.Fatalf("long input left files %v, want %v", keys(longFiles), keys(files))
			}
			for name, data := range files {
				if longFiles[name] != data {
					t.Fatalf("file %s holds %q after long input, want %q", name, longFiles[name], data)
				}
			}
		})
	}
}

// Input over the limit, cut in the middle or not JSON makes every hook print nothing and exit
// 0: a hook must never block a turn or a tool call because it could not read its own input.
func TestHookIsSilentOnInputItCannotRead(t *testing.T) {
	cases := hookCases(t)
	cases = append(cases, hookCase{"permission guard", func(t *testing.T) string {
		_, dir := guardFixture(t, 1, "c-9")
		return dir
	}, func(pad string) string {
		return `{"session_id":"c-9","tool_name":"Bash","tool_input":{"command":"` + pad + `"}}`
	}, func(c *clienv.Env) int { return permission.PermissionGuard(c, context.Background(), c.In) }})
	over := strings.Repeat("a", wire.HookInputLimit)
	for _, h := range cases {
		inputs := map[string]string{
			"over the limit": h.payload(over),
			"cut":            h.payload("")[:len(h.payload(""))/2],
			"not JSON":       "not json at all",
		}
		for kind, payload := range inputs {
			t.Run(h.name+"/"+kind, func(t *testing.T) {
				code, out, _ := runHook(t, h, h.fixture(t), payload)
				if code != 0 || out != "" {
					t.Fatalf("exit %d, output %q; want exit 0 and no output", code, out)
				}
			})
		}
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
