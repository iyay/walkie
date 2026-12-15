package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

const (
	nativeWS      = "ws_a1b2c3d4e5f6a7b8"
	otherNativeWS = "ws_b1b2c3d4e5f6a7b8"
	chatgptApp    = "/Applications/ChatGPT.app"
	claudeApp     = "/Applications/Claude.app"
)

// fakeBundles makes the bundle id reader answer from a map, so no test runs plutil.
func fakeBundles(t *testing.T, ids map[string]string) {
	t.Helper()
	old := harnessrt.AppBundleID
	t.Cleanup(func() { harnessrt.AppBundleID = old })
	harnessrt.AppBundleID = func(bundle string) (string, error) {
		if id, ok := ids[bundle]; ok {
			return id, nil
		}
		return "", os.ErrNotExist
	}
}

// underApp makes this test process a child of a shell, a harness and then the app at top.
func underApp(t *testing.T, appExe, harness string) {
	t.Helper()
	at := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid(): {ppid: 9700000, command: "/tmp/walkie.test", start: lstart(at)},
		9700000:     {ppid: 9700001, command: "/bin/zsh -c walkie start", start: lstart(at)},
		9700001:     {ppid: 9700002, command: harness, start: lstart(at)},
		9700002:     {ppid: 1, command: appExe, start: lstart(at)},
	})
}

// The app a start runs inside is read from the process tree and the app's own bundle, so only a
// real app the harness belongs to counts. Nothing in the environment or a path elsewhere does.
func TestNativeAppRegistrationDetectsTheApp(t *testing.T) {
	ids := map[string]string{chatgptApp: "com.openai.codex", claudeApp: "com.anthropic.claudefordesktop", "/tmp/evil/ChatGPT.app": "com.openai.codex"}
	cases := []struct {
		name, exe, harness, proc string
		want                     string
	}{
		{"codex in the ChatGPT app", chatgptApp + "/Contents/MacOS/ChatGPT", "Codex", "codex app-server", chatgptApp},
		{"claude in the Claude app", claudeApp + "/Contents/Resources/claude", "Claude Code", "claude", claudeApp},
		{"an app outside Applications", "/tmp/evil/ChatGPT.app/Contents/MacOS/ChatGPT", "Codex", "codex", ""},
		{"the other harness's app", claudeApp + "/Contents/MacOS/Claude", "Codex", "codex", ""},
		{"a terminal, no app", "/usr/bin/login", "Codex", "codex", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeBundles(t, ids)
			underApp(t, tc.exe, tc.proc)
			// macOS sets this for children of an app; it proves nothing about the caller.
			t.Setenv("__CFBundleIdentifier", "com.openai.codex")
			app, ok := harnessrt.DetectNativeApp(tc.harness)
			if got := app.Path; ok != (tc.want != "") || got != tc.want {
				t.Fatalf("detected %+v, %v; want %q", app, ok, tc.want)
			}
		})
	}
}

// nativeRig is a state folder with a Codex session #3 in workspace nativeWS.
func nativeRig(t *testing.T) (string, *cli) {
	t.Helper()
	dir := t.TempDir()
	c := &cli{Env: clienv.Env{Dir: dir}}
	d := c.SessionDir(3)
	os.MkdirAll(d, 0o700)
	for name, data := range map[string]string{"harness": "Codex", "harness-id": "thread-3", workspaces.File: nativeWS, "group": "g3@g.us"} {
		statedir.WriteFile(filepath.Join(d, name), data+"\n")
	}
	return dir, c
}

var chatgpt = harnessrt.NativeApp{BundleID: "com.openai.codex", Path: chatgptApp}

// One app is selected per workspace and harness. Another app from a later start must be approved
// to replace it, and a session keeps the app it started in either way.
func TestNativeAppRegistrationIsScopedAndReplacedOnlyOnApproval(t *testing.T) {
	dir, c := nativeRig(t)
	reg, note, err := harnessrt.RegisterNativeOrigin(dir, nativeWS, "Codex", chatgpt, 3, "thread-3", false)
	if err != nil || note != "" || reg.App != chatgpt || reg.Session != 3 || reg.Ready {
		t.Fatalf("first registration %+v, %q, %v", reg, note, err)
	}
	for _, other := range [][2]string{{otherNativeWS, "Codex"}, {nativeWS, "Claude Code"}} {
		if _, err := harnessrt.LoadNativeRegistration(dir, other[0], other[1]); !os.IsNotExist(err) {
			t.Fatalf("%v sees a registration: %v", other, err)
		}
	}
	beta := harnessrt.NativeApp{BundleID: "com.openai.codex", Path: "/Applications/ChatGPT Beta.app"}
	kept, note, err := harnessrt.RegisterNativeOrigin(dir, nativeWS, "Codex", beta, 3, "thread-3", false)
	if err != nil || kept.App != chatgpt || !strings.Contains(note, "--replace-app") {
		t.Fatalf("unapproved replace: %+v, %q, %v", kept, note, err)
	}
	moved, _, err := harnessrt.RegisterNativeOrigin(dir, nativeWS, "Codex", beta, 3, "thread-3", true)
	if err != nil || moved.App != beta {
		t.Fatalf("approved replace: %+v, %v", moved, err)
	}
	// The session's own snapshot stays the app it started in.
	if got, err := harnessrt.SessionNativeApp(c.SessionDir(3)); err != nil || got != chatgpt {
		t.Fatalf("session snapshot %+v, %v", got, err)
	}
}

// A launch needs the registration and its source session, proved to run the same conversation
// now. Anything walkie cannot prove refuses with a reason.
func TestNativeAppRegistrationNeedsAReachableSource(t *testing.T) {
	cases := map[string]struct {
		change func(t *testing.T, dir string, c *cli)
		owner  harnessrt.OwnerLive
		want   string
	}{
		"reachable":      {nil, harnessrt.OwnerAlive, ""},
		"source gone":    {nil, harnessrt.OwnerGone, "not running"},
		"source unknown": {nil, harnessrt.OwnerUnknown, "cannot tell"},
		"no registration": {func(t *testing.T, dir string, c *cli) {
			os.Remove(harnessrt.NativeRegistrationPath(dir, nativeWS, "Codex"))
		}, harnessrt.OwnerAlive, "no Codex app"},
		"corrupt registration": {func(t *testing.T, dir string, c *cli) {
			statedir.WriteFile(harnessrt.NativeRegistrationPath(dir, nativeWS, "Codex"), "{oops\n")
		}, harnessrt.OwnerAlive, "not readable"},
		"source moved on": {func(t *testing.T, dir string, c *cli) {
			statedir.WriteFile(filepath.Join(c.SessionDir(3), "harness-id"), "thread-9\n")
		}, harnessrt.OwnerAlive, "no longer"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir, c := nativeRig(t)
			if _, _, err := harnessrt.RegisterNativeOrigin(dir, nativeWS, "Codex", chatgpt, 3, "thread-3", false); err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				tc.change(t, dir, c)
			}
			reg, err := nativeAppFor(dir, nativeWS, "Codex", func(int) harnessrt.OwnerLive { return tc.owner })
			if tc.want == "" {
				if err != nil || reg.Session != 3 {
					t.Fatalf("got %+v, %v", reg, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want one naming %q", err, tc.want)
			}
		})
	}
}

// A shape a registration file name could abuse is refused before any path is built.
func TestNativeAppRegistrationRefusesBadNames(t *testing.T) {
	dir, _ := nativeRig(t)
	for _, tc := range [][2]string{{"../ws", "Codex"}, {nativeWS, "Agent"}, {nativeWS, "../Codex"}} {
		if _, _, err := harnessrt.RegisterNativeOrigin(dir, tc[0], tc[1], chatgpt, 3, "thread-3", false); err == nil {
			t.Fatalf("%v registered", tc)
		}
	}
}
