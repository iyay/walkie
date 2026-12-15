package app

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/installer"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
)

// loginTest points HOME at a fresh folder and replaces the service commands.
func loginTest(t *testing.T) (*cli, *[]string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	_, _, dir := newTestServer(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	var calls []string
	old := upkeep.LoginRunner
	upkeep.LoginRunner = func(name string, args ...string) error {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil
	}
	t.Cleanup(func() { upkeep.LoginRunner = old })
	return c, &calls
}

func TestLoginStartupIsOnDemandByDefault(t *testing.T) {
	c, calls := loginTest(t)
	plan := upkeep.LoginPlanFor()
	path, err := upkeep.LoginFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	// The plan says what would be written, and writes nothing.
	code, out, errOut := runTestCLI(t, c.Dir, "login", "plan")
	if code != 0 || !strings.Contains(out, path) {
		t.Fatalf("login plan: exit %d (%q %q)", code, out, errOut)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a plan must write nothing: %v", err)
	}
	// Default is on demand only.
	if code, out, _ := runTestCLI(t, c.Dir, "login", "status"); code != 0 || !strings.Contains(out, "off") {
		t.Fatalf("status: exit %d, out %q", code, out)
	}
	if len(*calls) != 0 {
		t.Fatalf("nothing may be registered before the user asks: %v", *calls)
	}
}

// The agent must come back after a crash but stay down when the daemon left on purpose
// (off mark, or another daemon already serves), or it would restart forever.
func TestLoginPlanRestartsOnlyOnFailure(t *testing.T) {
	content := platform.DefaultLoginPlan().Content
	switch runtime.GOOS {
	case "darwin":
		want := "<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>"
		if !strings.Contains(content, want) {
			t.Fatalf("plist must restart only on failure, got:\n%s", content)
		}
		if strings.Contains(content, "<key>KeepAlive</key><true/>") {
			t.Fatal("plist must not keep the daemon alive after a clean exit")
		}
	case "linux":
		if !strings.Contains(content, "Restart=on-failure") {
			t.Fatalf("unit must restart only on failure, got:\n%s", content)
		}
		// A watcher woken from WhatsApp runs inside this unit. Stopping the daemon must not
		// take it down too.
		if !strings.Contains(content, "KillMode=process") {
			t.Fatalf("unit must stop only the daemon, not the watchers it started, got:\n%s", content)
		}
	}
}

func TestLoginStartupWritesOnlyItsOwnService(t *testing.T) {
	c, calls := loginTest(t)
	plan := upkeep.LoginPlanFor()
	path, _ := upkeep.LoginFile(plan)
	// Another service in the same folder is none of walkie's business.
	other := filepath.Join(filepath.Dir(path), "com.example.other.plist")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runTestCLI(t, c.Dir, "login", "on"); code != 0 {
		t.Fatalf("login on: exit %d (%q %q)", code, out, errOut)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("service file: %v", err)
	}
	// The file is the service this release owns, holding the daemon command and the state
	// folder the caller runs with. The label differs per platform, so it is not asserted.
	for _, want := range []string{"daemon", c.Dir} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("service file lacks %q:\n%s", want, data)
		}
	}
	// Every platform registers the file through the command its plan names.
	tool := plan.Load[0][0]
	if !strings.Contains(strings.Join(*calls, "\n"), tool) {
		t.Fatalf("the service was written but never registered with %s: %v", tool, *calls)
	}
	// Idempotent: the same file, byte for byte, and no second registration of another service.
	before := len(*calls)
	if code, _, errOut := runTestCLI(t, c.Dir, "login", "on"); code != 0 {
		t.Fatalf("second login on: exit %d (%q)", code, errOut)
	}
	again, err := os.ReadFile(path)
	if err != nil || string(again) != string(data) {
		t.Fatalf("a repeated on changed the file: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("another service was removed: %v", err)
	}
	_ = before
}

func TestLoginStartupRemovesTheOldOwnedService(t *testing.T) {
	c, calls := loginTest(t)
	plan := upkeep.LoginPlanFor()
	oldPath, err := upkeep.HomePath(plan.Remove[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(oldPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runTestCLI(t, c.Dir, "login", "on"); code != 0 {
		t.Fatalf("login on: exit %d (%q)", code, errOut)
	}
	// The old source goes before the new one is loaded, or two services would start a daemon.
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("the old walkie service must be removed: %v", err)
	}
	// The old source is unregistered and removed before the new one is registered.
	joined := strings.Join(*calls, "\n")
	unloadAt := strings.Index(joined, plan.Unload[0][0])
	loadAt := strings.LastIndex(joined, plan.Load[0][0])
	if unloadAt < 0 || loadAt < 0 || unloadAt > loadAt {
		t.Fatalf("the old service must be unloaded before the new one loads: %v", *calls)
	}
}

func TestLoginStartupReportsAFailedRegistration(t *testing.T) {
	c, _ := loginTest(t)
	old := upkeep.LoginRunner
	upkeep.LoginRunner = func(name string, args ...string) error { return errors.New("launchd said no") }
	t.Cleanup(func() { upkeep.LoginRunner = old })
	code, _, errOut := runTestCLI(t, c.Dir, "login", "on")
	if code != 1 || !strings.Contains(errOut, "not loaded") {
		t.Fatalf("failed registration: exit %d, err %q", code, errOut)
	}
	// The file stays: the user can retry, and off still removes it.
	if code, out, _ := runTestCLI(t, c.Dir, "login", "off"); code != 0 || !strings.Contains(out, "off") {
		t.Fatalf("login off after a failure: exit %d, out %q", code, out)
	}
	path, _ := upkeep.LoginFile(upkeep.LoginPlanFor())
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("off must remove the file it owns: %v", err)
	}
}

// A service manager can keep the definition it loaded. So a file whose bytes change is
// forgotten first where the platform needs that; the same file and a new file are not.
func TestLoginStartupForgetsAChangedService(t *testing.T) {
	for _, tc := range []struct {
		name string
		// before is what the service file holds first: "" for no file, "same" for this release.
		before string
		forget bool
		// fail makes every forget command fail.
		fail bool
	}{
		{name: "a file with other bytes", before: "an older release wrote this", forget: true},
		{name: "the same bytes", before: "same"},
		{name: "no file"},
		{name: "a forget that fails", before: "an older release wrote this", forget: true, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, calls := loginTest(t)
			// The plan names the state folder, so it is built with the one the command runs with.
			t.Setenv("WALKIE_STATE", c.Dir)
			plan := upkeep.LoginPlanFor()
			path, _ := upkeep.LoginFile(plan)
			line := func(args []string) string {
				return args[0] + " " + strings.Join(upkeep.ServiceArgs(plan, args, path), " ")
			}
			var forgets, want []string
			for _, args := range plan.Forget {
				forgets = append(forgets, line(args))
			}
			// launchd is the manager that keeps the old definition; systemd reads the unit
			// again on the reload its Load already runs, and must not stop the daemon here.
			var wantForgets []string
			if runtime.GOOS == "darwin" {
				wantForgets = []string{"launchctl unload -w " + path}
			}
			if !slices.Equal(forgets, wantForgets) {
				t.Fatalf("this platform forgets with %q, want %q", forgets, wantForgets)
			}
			if tc.forget {
				want = append(want, forgets...)
			}
			for _, args := range plan.Load {
				want = append(want, line(args))
			}
			if tc.before != "" {
				before := tc.before
				if before == "same" {
					before = plan.Content
				}
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(before), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.fail {
				record := upkeep.LoginRunner
				upkeep.LoginRunner = func(name string, args ...string) error {
					if err := record(name, args...); err != nil {
						return err
					}
					if slices.Contains(forgets, name+" "+strings.Join(args, " ")) {
						return errors.New("no such service")
					}
					return nil
				}
			}
			code, _, errOut := runTestCLI(t, c.Dir, "login", "on")
			if code != 0 {
				t.Fatalf("login on: exit %d (%q)", code, errOut)
			}
			if !slices.Equal(*calls, want) {
				t.Fatalf("service commands %q, want %q", *calls, want)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != plan.Content {
				t.Fatalf("the service file is not this release's: %v", err)
			}
			// A forget that fails is said once and stops nothing: the service may not be loaded.
			wantLines := 0
			if tc.fail {
				wantLines = len(forgets)
			}
			if strings.Count(errOut, "\n") != wantLines {
				t.Fatalf("error lines %q, want %d", errOut, wantLines)
			}
		})
	}
}

// walkie update asks the new version to refresh. An installed login service then gets this
// release's content, for the binary an update puts in place; anything else is left alone.
func TestIntegrationRefreshBringsTheLoginServiceUpToDate(t *testing.T) {
	for _, tc := range []struct {
		name string
		// before makes what the service file holds first, from this release's plan and its
		// path; "" means no file.
		before func(plan platform.LoginPlan) string
		// refreshed says the file must end up as this release's, loaded again.
		refreshed bool
		fail      bool
	}{
		{name: "an older file", before: func(plan platform.LoginPlan) string { return plan.Content + "older\n" }, refreshed: true},
		{name: "no file", before: func(platform.LoginPlan) string { return "" }},
		{name: "the same bytes", before: func(plan platform.LoginPlan) string { return plan.Content }},
		{name: "a file that starts another binary",
			before: func(platform.LoginPlan) string { return platform.LoginPlanFor("/opt/other/walkie").Content + "older\n" }},
		// An update run with another WALKIE_STATE must not move the login daemon to it.
		{name: "a file for another state folder",
			before: func(plan platform.LoginPlan) string {
				state, _ := statedir.Path()
				return strings.ReplaceAll(plan.Content, state, "/other/state")
			}},
		{name: "a load that fails", before: func(plan platform.LoginPlan) string { return plan.Content + "older\n" }, refreshed: true, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, calls := loginTest(t)
			// The plan names the state folder, so it is built with the one the command runs with.
			t.Setenv("WALKIE_STATE", c.Dir)
			entry := filepath.Join(installer.HomeDir(), ".local", "bin", "walkie")
			plan := platform.LoginPlanFor(entry)
			path, _ := upkeep.LoginFile(plan)
			// The marks are what tells walkie's own file from another setup, so each one must
			// be in the file this release writes, and together they name the binary and state.
			for _, mark := range plan.Marks {
				if !strings.Contains(plan.Content, mark) {
					t.Fatalf("the plan's own file lacks its mark %q:\n%s", mark, plan.Content)
				}
			}
			if marks := strings.Join(plan.Marks, "\n"); !strings.Contains(marks, entry) || !strings.Contains(marks, c.Dir) {
				t.Fatalf("marks %q, want %s and %s named", plan.Marks, entry, c.Dir)
			}
			// A plain login on still builds the service for the binary that runs it.
			if exe, _ := statedir.ExePath(); !strings.Contains(platform.DefaultLoginPlan().Content, exe) {
				t.Fatalf("the plan of login on does not start %s", exe)
			}
			before := tc.before(plan)
			if before != "" {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(before), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.fail {
				record := upkeep.LoginRunner
				upkeep.LoginRunner = func(name string, args ...string) error {
					if err := record(name, args...); err != nil {
						return err
					}
					if name == plan.Load[0][0] && slices.Contains(args, plan.Load[0][1]) {
						return errors.New("the service manager said no")
					}
					return nil
				}
			}
			code, out, errOut := runTestCLI(t, c.Dir, "integrations", "refresh")
			if code != 0 || errOut != "" {
				t.Fatalf("refresh: exit %d out %q err %q", code, out, errOut)
			}
			after := ""
			if data, err := os.ReadFile(path); err == nil {
				after = string(data)
			}
			if !tc.refreshed {
				if after != before || len(*calls) != 0 || out != "" {
					t.Fatalf("file changed %v, commands %q, out %q; want nothing done", after != before, *calls, out)
				}
				return
			}
			if after != plan.Content {
				t.Fatalf("the service file is not this release's for %s:\n%s", entry, after)
			}
			loads := 0
			for _, call := range *calls {
				if strings.HasPrefix(call, plan.Load[len(plan.Load)-1][0]+" "+plan.Load[len(plan.Load)-1][1]) {
					loads++
				}
			}
			if !tc.fail {
				if out != "" || loads == 0 {
					t.Fatalf("out %q, commands %q; want a quiet refresh that loads the service", out, *calls)
				}
				return
			}
			if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "run `walkie login on` to try again\n") {
				t.Fatalf("out %q, want one warning that says to run walkie login on", out)
			}
		})
	}
}

func TestLoginStartupRefusesAHostilePath(t *testing.T) {
	// A quote in the home path would break the service file, so it is refused before writing.
	for _, home := range []string{"/tmp/we\"ird", "/tmp/new\nline", "/tmp/tab\there"} {
		t.Setenv("HOME", home)
		c := &cli{Env: clienv.Env{Dir: t.TempDir()}}
		plan := upkeep.LoginPlanFor()
		path, err := upkeep.LoginFile(plan)
		if err != nil {
			continue
		}
		if err := upkeep.CheckServicePath(path); err == nil {
			t.Fatalf("home %q must be refused", home)
		}
		if code, _, _ := runTestCLI(t, c.Dir, "login", "on"); code != 1 {
			t.Fatalf("home %q: exit %d, want 1", home, code)
		}
	}
}
