package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/platform"
	"walkie/internal/releases"
	"walkie/internal/releases/releasetest"
	"walkie/internal/upkeep"
	"walkie/internal/watching"
	"walkie/internal/wiring"
	"walkie/internal/wiring/wiringtest"
)

// newReleaseServer is the fake release source with one stable release of this version.
func newReleaseServer(t *testing.T, version, target string, files map[string]string) *releasetest.Server {
	t.Helper()
	return releasetest.NewServer(t, releases.TagPrefix+version, releases.AssetName(version, target), files)
}

// updateBundle writes a release archive for one version and target.
func updateBundle(t *testing.T, version, target string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	files := map[string]string{
		"walkie":        "binary " + version,
		"manifest.json": `{"name":"walkie","version":"` + version + `","target":"` + target + `"}`,
	}
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	path := filepath.Join(t.TempDir(), "walkie_"+version+"_bundle.tar.gz")
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUpdateCommandSwitchesAndRollsBack(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := t.TempDir()
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}

	// The first version becomes current.
	bundle := updateBundle(t, "1.0.0", releases.CurrentTarget())
	if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Bundle: bundle, Home: home, Dir: dir}, seams); err != nil {
		t.Fatalf("first update: %v", err)
	}
	entry := filepath.Join(home, ".local", "bin", "walkie")
	if data, err := os.ReadFile(entry); err != nil || string(data) != "binary 1.0.0" {
		t.Fatalf("entry after first update: %q %v", data, err)
	}
	// The second version replaces it, and the first stays on disk.
	bundle2 := updateBundle(t, "2.0.0", releases.CurrentTarget())
	if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Bundle: bundle2, Home: home, Dir: dir}, seams); err != nil {
		t.Fatalf("second update: %v", err)
	}
	if data, err := os.ReadFile(entry); err != nil || string(data) != "binary 2.0.0" {
		t.Fatalf("entry after second update: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(releases.AppVersionsDir(home), "1.0.0", "walkie")); err != nil {
		t.Fatalf("the previous version was removed: %v", err)
	}
	// Rollback repoints to it.
	back, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Rollback: true, Home: home, Dir: dir}, seams)
	if err != nil || back != "1.0.0" {
		t.Fatalf("rollback: %q %v", back, err)
	}
	if data, err := os.ReadFile(entry); err != nil || string(data) != "binary 1.0.0" {
		t.Fatalf("entry after rollback: %q %v", data, err)
	}
}

func TestUpdateCommandRefusesWhatItCannotReplace(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	home := t.TempDir()
	seams := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}

	// A watched session blocks the update, and the running app stays.
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	startSession(t, dir, "work")
	old := platform.ProcessCommand
	platform.ProcessCommand = func(int) string { return "walkie watch 1" }
	t.Cleanup(func() { platform.ProcessCommand = old })
	c := &cli{Env: clienv.Env{Dir: dir}}
	// A watched session holds a live lease, which is what the update refuses.
	if err := watching.WriteLease(&c.Env, 1); err != nil {
		t.Fatal(err)
	}
	bundle := updateBundle(t, "1.0.0", releases.CurrentTarget())
	if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Bundle: bundle, Home: home, Dir: dir}, seams); err == nil || !strings.Contains(err.Error(), "watched") {
		t.Fatalf("watched session: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "walkie")); !os.IsNotExist(err) {
		t.Fatalf("a refused update installed something: %v", err)
	}

	// A package for another machine is refused, and leaves nothing staged.
	watching.ClearLease(&c.Env, 1)
	foreign := updateBundle(t, "1.0.1", "plan9/arm64")
	if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Bundle: foreign, Home: home, Dir: dir}, seams); err == nil || !strings.Contains(err.Error(), "built for") {
		t.Fatalf("foreign target: %v", err)
	}
	if _, err := os.Stat(filepath.Join(releases.AppVersionsDir(home), "1.0.1")); !os.IsNotExist(err) {
		t.Fatalf("a refused package was left staged: %v", err)
	}

	// A daemon still running is a writer: refuse before replacing its files.
	seams.DaemonRunning = func(string) bool { return true }
	if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Bundle: bundle, Home: home, Dir: dir}, seams); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("running daemon: %v", err)
	}

	// A rollback with nothing recorded is a refusal, not a crash.
	if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Rollback: true, Home: home}, seams); err == nil || !strings.Contains(err.Error(), "no previous version") {
		t.Fatalf("empty rollback: %v", err)
	}
}

func TestUpdateCommandKeepsTheHelpersWithTheirVersion(t *testing.T) {
	// A version's helpers live beside the entry binary, so a new binary never runs an old
	// helper, and the version not carrying helpers removes the old ones.
	home := t.TempDir()
	bundle := updateBundleWithHelpers(t, "1.0.0", map[string]string{"walkie-transcribe": "helper 1"})
	if err := cmdline.InstallBundle(bundle, home, "1.0.0"); err != nil {
		t.Fatalf("install: %v", err)
	}
	helper := filepath.Join(home, ".local", "bin", "helpers", "walkie-transcribe")
	if data, err := os.ReadFile(helper); err != nil || string(data) != "helper 1" {
		t.Fatalf("helper after install: %q %v", data, err)
	}
	// The install recorded the version, so the first update has a previous one.
	if state := mustReadUpdateState(t, home); state.Current != "1.0.0" {
		t.Fatalf("state after install: %+v", state)
	}
	// A version without helpers replaces the old ones with nothing.
	plain := updateBundle(t, "2.0.0", releases.CurrentTarget())
	if err := cmdline.InstallBundle(plain, home, "2.0.0"); err != nil {
		t.Fatalf("second install: %v", err)
	}
	if _, err := os.Stat(helper); !os.IsNotExist(err) {
		t.Fatalf("an old helper outlived its version: %v", err)
	}
	// And the previous version is recorded for a rollback.
	if state := mustReadUpdateState(t, home); state.Previous != "1.0.0" || state.Current != "2.0.0" {
		t.Fatalf("state after second install: %+v", state)
	}
}

// updateBundleWithHelpers builds an archive whose helpers folder holds the named files.
func updateBundleWithHelpers(t *testing.T, version string, helpers map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	files := map[string]string{
		"walkie":        "binary " + version,
		"manifest.json": `{"name":"walkie","version":"` + version + `","target":"` + releases.CurrentTarget() + `"}`,
	}
	for name, body := range files {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	for name, body := range helpers {
		tw.WriteHeader(&tar.Header{Name: "helpers/" + name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	path := filepath.Join(t.TempDir(), "walkie_"+version+"_bundle.tar.gz")
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUpdateCommandMovesTheHelpersWithTheBinary(t *testing.T) {
	// The switch itself replaces the helpers, so a new binary never runs an old one.
	home := t.TempDir()
	first := updateBundleWithHelpers(t, "1.0.0", map[string]string{"walkie-transcribe": "helper 1"})
	if err := cmdline.InstallBundle(first, home, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(home, ".local", "bin", "helpers", "walkie-transcribe")
	if data, _ := os.ReadFile(helper); string(data) != "helper 1" {
		t.Fatalf("helper after install: %q", data)
	}
	// An update through the switch carries the second version's helper.
	second := updateBundleWithHelpers(t, "2.0.0", map[string]string{"walkie-transcribe": "helper 2"})
	if _, err := upkeep.PlaceVersion(second, home, "2.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := upkeep.ActivateVersion(home, "2.0.0", "1.0.0"); err != nil {
		t.Fatalf("activate: %v", err)
	}
	if data, _ := os.ReadFile(helper); string(data) != "helper 2" {
		t.Fatalf("the update left an old helper beside the new binary: %q", data)
	}
}

func TestUpdateCommandWithoutABundleUsesTheLatestRelease(t *testing.T) {
	// No version and no bundle: the pinned source names the version, and the switch uses it.
	// The test points the release client at a local server by overriding the source.
	manifest := `{"name":"walkie","version":"3.1.0","target":"` + releases.CurrentTarget() + `"}`
	server := newReleaseServer(t, "3.1.0", releases.CurrentTarget(), map[string]string{"manifest.json": manifest})
	oldBase := releases.SourceBase
	releases.SourceBase = server.URL
	oldClient := releases.SourceHTTP
	releases.SourceHTTP = server.Client()
	t.Cleanup(func() { releases.SourceBase, releases.SourceHTTP = oldBase, oldClient })

	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := t.TempDir()
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}
	version, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Home: home, Dir: dir}, seams)
	if err != nil {
		t.Fatalf("bundle-less update: %v", err)
	}
	if version != "3.1.0" {
		t.Fatalf("version %q, want the latest release", version)
	}
	if data, err := os.ReadFile(filepath.Join(home, ".local", "bin", "walkie")); err != nil || len(data) == 0 {
		t.Fatalf("entry after update: %v", err)
	}
	if state := mustReadUpdateState(t, home); state.Current != "3.1.0" {
		t.Fatalf("state %+v", state)
	}
}

// rawBundle writes an archive with the given file name and manifest text, so a test can
// build bundles whose name and manifest disagree or are hostile.
func rawBundle(t *testing.T, name, manifest string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for file, body := range map[string]string{"walkie": "binary from " + name, "manifest.json": manifest} {
		tw.WriteHeader(&tar.Header{Name: file, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUpdateCommandNeverReplacesAnInstalledVersion(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := t.TempDir()
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}
	update := func(bundle string) error {
		_, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Bundle: bundle, Home: home, Dir: dir}, seams)
		return err
	}
	if err := update(updateBundle(t, "1.0.0", releases.CurrentTarget())); err != nil {
		t.Fatal(err)
	}
	if err := update(updateBundle(t, "2.0.0", releases.CurrentTarget())); err != nil {
		t.Fatal(err)
	}
	intact := func(step string) {
		t.Helper()
		for _, v := range []string{"1.0.0", "2.0.0"} {
			if data, err := os.ReadFile(filepath.Join(releases.AppVersionsDir(home), v, "walkie")); err != nil || string(data) != "binary "+v {
				t.Fatalf("%s: version %s folder changed: %q %v", step, v, data, err)
			}
		}
		if state := mustReadUpdateState(t, home); state.Current != "2.0.0" || state.Previous != "1.0.0" {
			t.Fatalf("%s: state changed: %+v", step, state)
		}
	}

	// The current version again is refused, and its folder and the rollback stay.
	if err := update(updateBundle(t, "2.0.0", releases.CurrentTarget())); err == nil || !strings.Contains(err.Error(), "already") {
		t.Fatalf("same version: %v", err)
	}
	intact("same version")

	// A broken archive named like the current version touches nothing.
	broken := filepath.Join(t.TempDir(), "walkie_2.0.0_"+strings.ReplaceAll(releases.CurrentTarget(), "/", "_")+".tar.gz")
	os.WriteFile(broken, []byte("not gzip"), 0600)
	if err := update(broken); err == nil {
		t.Fatal("a broken archive was accepted")
	}
	intact("broken archive")

	// A version that walks out of the versions folder is refused, whatever the name says.
	for _, v := range []string{"..", ".", "../x", "a/b", "0.0.0", ""} {
		hostile := rawBundle(t, "walkie_"+strings.ReplaceAll(v, "/", "-")+"_x.tar.gz", `{"version":"`+v+`","target":"`+releases.CurrentTarget()+`"}`)
		if err := update(hostile); err == nil {
			t.Fatalf("version %q was accepted", v)
		}
		intact("version " + v)
	}
	if _, err := os.Stat(releases.UpdateStatePath(home)); err != nil {
		t.Fatalf("the app folder lost its state: %v", err)
	}

	// A manifest with no target is not proof the package fits this machine.
	if err := update(rawBundle(t, "walkie_3.0.0_x.tar.gz", `{"version":"3.0.0"}`)); err == nil || !strings.Contains(err.Error(), "target") {
		t.Fatalf("no target: %v", err)
	}
	intact("no target")
	// The manifest decides the version, not the file name.
	if err := update(rawBundle(t, "walkie_9.9.9_x.tar.gz", `{"version":"3.0.0","target":"`+releases.CurrentTarget()+`"}`)); err != nil {
		t.Fatalf("renamed bundle: %v", err)
	}
	if state := mustReadUpdateState(t, home); state.Current != "3.0.0" || state.Previous != "2.0.0" {
		t.Fatalf("a renamed bundle was recorded by its name: %+v", state)
	}
}

func TestInstallBundleChecksLikeUpdate(t *testing.T) {
	home := t.TempDir()
	// A package for another machine never becomes the entry.
	if err := cmdline.InstallBundle(updateBundle(t, "1.0.0", "plan9/arm64"), home, "1.0.0"); err == nil || !strings.Contains(err.Error(), "built for") {
		t.Fatalf("foreign install: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "walkie")); !os.IsNotExist(err) {
		t.Fatalf("a foreign package was installed: %v", err)
	}
	// Installing the same version twice keeps the real previous one for rollback.
	if err := cmdline.InstallBundle(updateBundle(t, "1.0.0", releases.CurrentTarget()), home, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := cmdline.InstallBundle(updateBundle(t, "2.0.0", releases.CurrentTarget()), home, "2.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := cmdline.InstallBundle(updateBundle(t, "2.0.0", releases.CurrentTarget()), home, "2.0.0"); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if state := mustReadUpdateState(t, home); state.Current != "2.0.0" || state.Previous != "1.0.0" {
		t.Fatalf("a reinstall lost the previous version: %+v", state)
	}
	// A name the manifest contradicts is refused, so the wizard never records a wrong version.
	if err := cmdline.InstallBundle(updateBundle(t, "3.0.0", releases.CurrentTarget()), home, "4.0.0"); err == nil {
		t.Fatal("a bundle whose manifest disagrees with its version was installed")
	}
}

func TestUpdateFromAReleaseReportsTheRealRefusal(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}
	serve := func(tag string, files map[string]string) {
		server := newReleaseServer(t, tag, releases.CurrentTarget(), files)
		oldBase, oldClient := releases.SourceBase, releases.SourceHTTP
		releases.SourceBase, releases.SourceHTTP = server.URL, server.Client()
		t.Cleanup(func() { releases.SourceBase, releases.SourceHTTP = oldBase, oldClient })
	}
	// An archive that cannot be unpacked says so, not that some manifest is missing.
	serve("3.1.0", map[string]string{"../escape": "x"})
	if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Home: t.TempDir(), Dir: dir}, seams); err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Fatalf("unsafe archive: %v", err)
	}
	// A release whose package says it is another version is refused.
	serve("3.2.0", map[string]string{"manifest.json": `{"version":"3.1.0","target":"` + releases.CurrentTarget() + `"}`})
	if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Home: t.TempDir(), Dir: dir}, seams); err == nil || !strings.Contains(err.Error(), "3.1.0") {
		t.Fatalf("mismatched release: %v", err)
	}
}

func TestRollbackSaysItsTargetIsGoneBeforeAskingAboutTheDaemon(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := t.TempDir()
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}
	for _, v := range []string{"1.0.0", "2.0.0"} {
		if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Bundle: updateBundle(t, v, releases.CurrentTarget()), Home: home, Dir: dir}, seams); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(releases.AppVersionsDir(home), "1.0.0", "walkie")); err != nil {
		t.Fatal(err)
	}
	// Stopping the daemon would not help: the version to go back to is gone, so say that.
	seams.DaemonRunning = func(string) bool { return true }
	_, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Rollback: true, Home: home, Dir: dir}, seams)
	if err == nil || !strings.Contains(err.Error(), "the previous version 1.0.0 is gone") || strings.Contains(err.Error(), "daemon") {
		t.Fatalf("rollback to a missing version under a running daemon: %v", err)
	}
}

func TestRollbackRefusesARunningDaemon(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := t.TempDir()
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}
	for _, v := range []string{"1.0.0", "2.0.0"} {
		if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Bundle: updateBundle(t, v, releases.CurrentTarget()), Home: home, Dir: dir}, seams); err != nil {
			t.Fatal(err)
		}
	}
	// The daemon still runs the current binary and its helpers: they must not move under it.
	seams.DaemonRunning = func(string) bool { return true }
	if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Rollback: true, Home: home, Dir: dir}, seams); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("rollback under a running daemon: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(home, ".local", "bin", "walkie")); string(data) != "binary 2.0.0" {
		t.Fatalf("the entry moved under a running daemon: %q", data)
	}
	// Stopped, the rollback goes ahead.
	seams.DaemonRunning = func(string) bool { return false }
	if back, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Rollback: true, Home: home, Dir: dir}, seams); err != nil || back != "1.0.0" {
		t.Fatalf("rollback stopped: %q %v", back, err)
	}
}

// updateBundleWithPlugin is a release archive that also carries the OpenCode plugin file.
// Its binary is this test program standing in for walkie, so the refresh really runs.
func updateBundleWithPlugin(t *testing.T, version string) string {
	t.Helper()
	return updateBundleRunning(t, version, walkieStandIn())
}

// walkieStandIn is a binary that runs this test program as walkie: a version folder's
// binary must run for the refresh that update asks it to do.
func walkieStandIn() string {
	self, err := os.Executable()
	if err != nil {
		self = os.Args[0]
	}
	// A single quote inside single quotes is closed, escaped and opened again.
	quoted := "'" + strings.ReplaceAll(self, "'", `'\''`) + "'"
	return "#!/bin/sh\nWALKIE_TEST_CHILD=1 exec " + quoted + " -test.run='^TestWalkieChildProcess$' -- \"$@\"\n"
}

// TestWalkieChildProcess is not a test: it is walkie itself, run by a stand-in binary.
func TestWalkieChildProcess(t *testing.T) {
	if os.Getenv("WALKIE_TEST_CHILD") != "1" {
		t.Skip("only runs as a stand-in binary")
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	// No temp folder: os.Exit skips the cleanup, and the refresh never reads a state folder.
	c := &cmdline.CLI{Env: clienv.Env{In: os.Stdin, Out: os.Stdout, Err: os.Stderr}}
	os.Exit(c.Run(context.Background(), args))
}

// updateBundleRunning is a release archive with the OpenCode plugin and the given binary.
func updateBundleRunning(t *testing.T, version, binary string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	files := map[string]string{
		"walkie":                          binary,
		"manifest.json":                   `{"name":"walkie","version":"` + version + `","target":"` + releases.CurrentTarget() + `"}`,
		"SKILL.md":                        "skill " + version + "\n",
		"integrations/opencode/walkie.ts": "plugin " + version + "\n",
	}
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	path := filepath.Join(t.TempDir(), "walkie_"+version+"_bundle.tar.gz")
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// runUpdateCommand runs `walkie update` with the given arguments and returns the exit code
// and what it printed to stderr.
func runUpdateCommand(t *testing.T, dir string, args ...string) (int, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	c := &cli{Env: clienv.Env{Dir: dir, Out: &out, Err: &errOut}}
	code := upkeep.UpdateCommand(&c.Env, context.Background(), args)
	return code, errOut.String()
}

func TestUpdateCommandRefreshesTheIntegrations(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := wiringtest.HarnessHome(t, ".config/opencode")
	t.Setenv("HOME", home)
	plugin := filepath.Join(home, ".config", "opencode", "plugins", "walkie.ts")
	wantPlugin := func(want string) {
		t.Helper()
		if data, _ := os.ReadFile(plugin); string(data) != want {
			t.Fatalf("plugin %q, want %q", data, want)
		}
	}

	// The first version is current, and the plugin is installed from it.
	if code, errText := runUpdateCommand(t, dir, "--bundle", updateBundleWithPlugin(t, "1.0.0")); code != 0 {
		t.Fatalf("first update: exit %d: %s", code, errText)
	}
	if _, _, err := wiring.InstallIntegrations(home, []string{"OpenCode"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	wantPlugin("plugin 1.0.0\n")

	// An update moves the plugin to the new version, and says nothing when all is well.
	code, errText := runUpdateCommand(t, dir, "--bundle", updateBundleWithPlugin(t, "2.0.0"))
	if code != 0 || errText != "" {
		t.Fatalf("second update: exit %d: %q", code, errText)
	}
	wantPlugin("plugin 2.0.0\n")

	// A rollback moves it back.
	if code, errText := runUpdateCommand(t, dir, "--rollback"); code != 0 || errText != "" {
		t.Fatalf("rollback: exit %d: %q", code, errText)
	}
	wantPlugin("plugin 1.0.0\n")

	// A file the user edited stays as it is. That is one warning, and the update still succeeds.
	edited := "my own plugin\n"
	if err := os.WriteFile(plugin, []byte(edited), 0600); err != nil {
		t.Fatal(err)
	}
	code, errText = runUpdateCommand(t, dir, "--bundle", updateBundleWithPlugin(t, "3.0.0"))
	if code != 0 {
		t.Fatalf("update with an edited plugin: exit %d: %s", code, errText)
	}
	if !strings.HasPrefix(errText, "walkie update: ") || !strings.Contains(errText, "was edited") || strings.Count(errText, "\n") != 1 {
		t.Fatalf("stderr %q, want one warning line", errText)
	}
	wantPlugin(edited)
}

func TestUpdateCommandRefreshesLegacyCodexSkill(t *testing.T) {
	for _, edited := range []bool{false, true} {
		name := "migrated"
		if edited {
			name = "warning"
		}
		t.Run(name, func(t *testing.T) {
			_, _, dir := newTestServer(t)
			clearHarnessEnv(t)
			home, old, dest := legacySkillHome(t, false)
			t.Setenv("HOME", home)
			if edited {
				if err := os.WriteFile(old, []byte("edited skill\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			code, warning := runUpdateCommand(t, dir, "--bundle", updateBundleWithPlugin(t, "3.0.0"))
			if code != 0 {
				t.Fatalf("update failed: %s", warning)
			}
			if edited {
				if !strings.HasPrefix(warning, "walkie update: ") || !strings.Contains(warning, old) || strings.Count(warning, "\n") != 1 {
					t.Fatalf("migration warning not forwarded once: %q", warning)
				}
			} else {
				if warning != "" {
					t.Fatalf("successful migration warning: %q", warning)
				}
				if got := wiringtest.ReadTextOrEmpty(t, dest); got != "skill 3.0.0\n" {
					t.Fatalf("updated shared skill = %q", got)
				}
			}
		})
	}
}

func TestUpdateCommandAsksTheCurrentVersionToRefresh(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := wiringtest.HarnessHome(t, ".config/opencode")
	t.Setenv("HOME", home)
	// Each version's binary says who it is, so the warning shows which one did the refresh.
	speaks := func(version string) string {
		return "#!/bin/sh\n[ \"$1 $2\" = \"integrations refresh\" ] && echo \"refreshed by " + version + "\"\n"
	}
	if code, errText := runUpdateCommand(t, dir, "--bundle", updateBundleRunning(t, "1.0.0", speaks("1.0.0"))); code != 0 {
		t.Fatalf("first update: exit %d: %s", code, errText)
	}
	if _, _, err := wiring.InstallIntegrations(home, []string{"OpenCode"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	code, errText := runUpdateCommand(t, dir, "--bundle", updateBundleRunning(t, "2.0.0", speaks("2.0.0")))
	if code != 0 || errText != "walkie update: refreshed by 2.0.0\n" {
		t.Fatalf("update: exit %d: %q", code, errText)
	}
	code, errText = runUpdateCommand(t, dir, "--rollback")
	if code != 0 || errText != "walkie update: refreshed by 1.0.0\n" {
		t.Fatalf("rollback: exit %d: %q", code, errText)
	}
}

func TestUpdateCommandWarnsWhenTheCurrentVersionCannotRefresh(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := wiringtest.HarnessHome(t, ".config/opencode")
	t.Setenv("HOME", home)
	if code, errText := runUpdateCommand(t, dir, "--bundle", updateBundleWithPlugin(t, "1.0.0")); code != 0 {
		t.Fatalf("first update: exit %d: %s", code, errText)
	}
	if _, _, err := wiring.InstallIntegrations(home, []string{"OpenCode"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	// A version from before the command answers with its whole usage text and exit 2.
	olderVersion := "#!/bin/sh\ncat >&2 <<'WALKIE_USAGE'\n" + cmdline.UsageText + "WALKIE_USAGE\nexit 2\n"
	for _, tc := range []struct {
		version, binary, want string
	}{
		{"2.0.0", olderVersion, "walkie update: walkie 2.0.0 is older than the integration refresh, so its integration files were left as they are; run `walkie install` to bring them to 2.0.0\n"},
		// A real failure keeps its own last line, so the user sees why.
		{"3.0.0", "#!/bin/sh\necho 'walkie: the state folder is locked' >&2\nexit 2\n", "walkie update: walkie 3.0.0 could not refresh the integration files (exit status 2: walkie: the state folder is locked); run `walkie install` to try again\n"},
		{"4.0.0", "#!/bin/sh\nexit 3\n", "walkie update: walkie 4.0.0 could not refresh the integration files (exit status 3); run `walkie install` to try again\n"},
	} {
		code, errText := runUpdateCommand(t, dir, "--bundle", updateBundleRunning(t, tc.version, tc.binary))
		if code != 0 || errText != tc.want {
			t.Fatalf("%s: exit %d\n got: %q\nwant: %q", tc.version, code, errText, tc.want)
		}
	}
}

func TestUpdateCommandWithNothingInstalledRunsNoRefresh(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	t.Setenv("HOME", wiringtest.HarnessHome(t, ".config/opencode"))
	// No integration was ever installed, so even a version that cannot refresh says nothing.
	old := "#!/bin/sh\nexit 2\n"
	for _, version := range []string{"1.0.0", "2.0.0"} {
		if code, errText := runUpdateCommand(t, dir, "--bundle", updateBundleRunning(t, version, old)); code != 0 || errText != "" {
			t.Fatalf("update to %s: exit %d: %q", version, code, errText)
		}
	}
}

// A login service is refreshed by the new version too, so one that is installed is reason
// enough to ask, even when no integration ever was.
func TestUpdateCommandAsksToRefreshForALoginServiceAlone(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := wiringtest.HarnessHome(t, ".config/opencode")
	t.Setenv("HOME", home)
	service := filepath.Join(home, upkeep.LoginPlanFor().Path)
	if err := os.MkdirAll(filepath.Dir(service), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(service, []byte("an older release wrote this"), 0600); err != nil {
		t.Fatal(err)
	}
	speaks := "#!/bin/sh\n[ \"$1 $2\" = \"integrations refresh\" ] && echo \"asked to refresh\"\n"
	code, errText := runUpdateCommand(t, dir, "--bundle", updateBundleRunning(t, "1.0.0", speaks))
	if code != 0 || errText != "walkie update: asked to refresh\n" {
		t.Fatalf("update: exit %d: %q", code, errText)
	}
}

func TestIntegrationsRefreshCommandIsHidden(t *testing.T) {
	if strings.Contains(cmdline.UsageText, "integrations") {
		t.Fatal("the refresh command is listed in the usage text")
	}
	// Set first, so a broken command can never refresh the real home's files.
	t.Setenv("HOME", t.TempDir())
	for _, args := range [][]string{{"integrations"}, {"integrations", "refresh", "extra"}, {"integrations", "list"}} {
		var out, errOut bytes.Buffer
		c := &cmdline.CLI{Env: clienv.Env{Dir: t.TempDir(), Out: &out, Err: &errOut}}
		if code := c.Run(context.Background(), args); code != 2 {
			t.Fatalf("%v: exit %d, want a usage error", args, code)
		}
	}
	var out, errOut bytes.Buffer
	c := &cmdline.CLI{Env: clienv.Env{Dir: t.TempDir(), Out: &out, Err: &errOut}}
	if code := c.Run(context.Background(), []string{"integrations", "refresh"}); code != 0 || out.String() != "" {
		t.Fatalf("refresh with nothing installed: exit %d out %q err %q", code, out.String(), errOut.String())
	}
}

func TestUpdateCommandRefusedRollbackRefreshesNothing(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := wiringtest.HarnessHome(t, ".config/opencode")
	t.Setenv("HOME", home)
	if code, errText := runUpdateCommand(t, dir, "--bundle", updateBundleWithPlugin(t, "1.0.0")); code != 0 {
		t.Fatalf("update: exit %d: %s", code, errText)
	}
	if _, _, err := wiring.InstallIntegrations(home, []string{"OpenCode"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	// The current version's file now differs from the installed plugin, so a refresh would show.
	asset := filepath.Join(releases.AppVersionsDir(home), "1.0.0", "integrations", "opencode", "walkie.ts")
	if err := os.WriteFile(asset, []byte("plugin changed\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// No previous version is recorded, so the rollback is refused.
	code, errText := runUpdateCommand(t, dir, "--rollback")
	if code != 1 || !strings.Contains(errText, "no previous version") {
		t.Fatalf("rollback: exit %d: %q", code, errText)
	}
	plugin := filepath.Join(home, ".config", "opencode", "plugins", "walkie.ts")
	if data, _ := os.ReadFile(plugin); string(data) != "plugin 1.0.0\n" {
		t.Fatalf("a refused rollback touched the plugin: %q", data)
	}
}

func TestUpdateCommandRefusedUpdateRefreshesNothing(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := wiringtest.HarnessHome(t, ".config/opencode")
	t.Setenv("HOME", home)
	if code, errText := runUpdateCommand(t, dir, "--bundle", updateBundleWithPlugin(t, "1.0.0")); code != 0 {
		t.Fatalf("update: exit %d: %s", code, errText)
	}
	if _, _, err := wiring.InstallIntegrations(home, []string{"OpenCode"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	// The current version's file now differs from the installed plugin, so a refresh would show.
	asset := filepath.Join(releases.AppVersionsDir(home), "1.0.0", "integrations", "opencode", "walkie.ts")
	if err := os.WriteFile(asset, []byte("plugin changed\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// The same version again is refused, and that is not a rollback.
	code, errText := runUpdateCommand(t, dir, "--bundle", updateBundleWithPlugin(t, "1.0.0"))
	if code != 1 || !strings.Contains(errText, "already the current version") {
		t.Fatalf("repeat update: exit %d: %q", code, errText)
	}
	plugin := filepath.Join(home, ".config", "opencode", "plugins", "walkie.ts")
	if data, _ := os.ReadFile(plugin); string(data) != "plugin 1.0.0\n" {
		t.Fatalf("a refused update touched the plugin: %q", data)
	}
}

// seedVersions puts version folders on disk the way earlier updates left them, and records
// which one is current and which one is previous.
func seedVersions(t *testing.T, home, current, previous string, versions ...string) {
	t.Helper()
	for _, v := range versions {
		d := filepath.Join(releases.AppVersionsDir(home), v)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "walkie"), []byte("binary "+v), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := releases.WriteUpdateState(home, releases.UpdateState{Current: current, Previous: previous}); err != nil {
		t.Fatal(err)
	}
}

// versionFolders lists every folder in the versions folder, dot names included.
func versionFolders(t *testing.T, home string) []string {
	t.Helper()
	entries, err := os.ReadDir(releases.AppVersionsDir(home))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

// Every update used to leave its old folder behind, about 18 MB each. A rollback needs only
// the previous one, so the rest go, and a staging folder is never walkie's to remove.
func TestUpdateKeepsOnlyCurrentAndPrevious(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := t.TempDir()
	seedVersions(t, home, "0.1.3", "0.1.2", "0.1.1", "0.1.2", "0.1.3")
	if err := os.MkdirAll(filepath.Join(releases.AppVersionsDir(home), ".staging-x"), 0o700); err != nil {
		t.Fatal(err)
	}
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}
	if _, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Bundle: updateBundle(t, "0.1.4", releases.CurrentTarget()), Home: home, Dir: dir}, seams); err != nil {
		t.Fatalf("update: %v", err)
	}
	if got := strings.Join(versionFolders(t, home), " "); got != ".staging-x 0.1.3 0.1.4" {
		t.Fatalf("version folders after the update: %s", got)
	}
}

// A rollback swaps current and previous, so both stay, and a stray older folder goes.
func TestRollbackKeepsBothVersionsAndDropsStrays(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := t.TempDir()
	seedVersions(t, home, "0.1.4", "0.1.3", "0.1.1", "0.1.3", "0.1.4")
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}
	if back, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Rollback: true, Home: home, Dir: dir}, seams); err != nil || back != "0.1.3" {
		t.Fatalf("rollback: %q %v", back, err)
	}
	if got := strings.Join(versionFolders(t, home), " "); got != "0.1.3 0.1.4" {
		t.Fatalf("version folders after the rollback: %s", got)
	}
}

// Only a switch that is fully recorded may remove anything. Every refusal and every failed
// switch must leave each version folder where it was.
func TestRefusedOrFailedUpdateRemovesNoVersion(t *testing.T) {
	stopped := func(string) bool { return false }
	running := func(string) bool { return true }
	cases := []struct {
		name    string
		opts    func(t *testing.T) upkeep.UpdateOptions
		running func(string) bool
		breakIt func(t *testing.T, c *cli, home, dir string)
	}{
		{"already current", func(t *testing.T) upkeep.UpdateOptions {
			return upkeep.UpdateOptions{Bundle: updateBundle(t, "0.1.3", releases.CurrentTarget())}
		}, stopped, nil},
		{"daemon running", func(t *testing.T) upkeep.UpdateOptions {
			return upkeep.UpdateOptions{Bundle: updateBundle(t, "0.1.4", releases.CurrentTarget())}
		}, running, nil},
		{"package for another machine", func(t *testing.T) upkeep.UpdateOptions {
			return upkeep.UpdateOptions{Bundle: updateBundle(t, "0.1.4", "plan9/arm64")}
		}, stopped, nil},
		{"rollback with the daemon running", func(t *testing.T) upkeep.UpdateOptions { return upkeep.UpdateOptions{Rollback: true} }, running, nil},
		{"watched session", func(t *testing.T) upkeep.UpdateOptions {
			return upkeep.UpdateOptions{Bundle: updateBundle(t, "0.1.4", releases.CurrentTarget())}
		}, stopped,
			func(t *testing.T, c *cli, home, dir string) {
				t.Setenv("WALKIE_HARNESS", "Claude Code")
				startSession(t, dir, "work")
				old := platform.ProcessCommand
				platform.ProcessCommand = func(int) string { return "walkie watch 1" }
				t.Cleanup(func() { platform.ProcessCommand = old })
				if err := watching.WriteLease(&c.Env, 1); err != nil {
					t.Fatal(err)
				}
			}},
		{"switch fails", func(t *testing.T) upkeep.UpdateOptions {
			return upkeep.UpdateOptions{Bundle: updateBundle(t, "0.1.4", releases.CurrentTarget())}
		}, stopped,
			func(t *testing.T, c *cli, home, dir string) {
				// A file where the bin folder belongs makes the binary copy fail.
				if err := os.MkdirAll(filepath.Join(home, ".local"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(home, ".local", "bin"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}},
		{"state write fails", func(t *testing.T) upkeep.UpdateOptions {
			return upkeep.UpdateOptions{Bundle: updateBundle(t, "0.1.4", releases.CurrentTarget())}
		}, stopped,
			func(t *testing.T, c *cli, home, dir string) {
				// A folder where the state file belongs makes the final rename fail.
				path := releases.UpdateStatePath(home)
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
					t.Fatal(err)
				}
			}},
		{"rollback switch fails", func(t *testing.T) upkeep.UpdateOptions { return upkeep.UpdateOptions{Rollback: true} }, stopped,
			func(t *testing.T, c *cli, home, dir string) {
				// A file where the bin folder belongs makes the binary copy fail.
				if err := os.MkdirAll(filepath.Join(home, ".local"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(home, ".local", "bin"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}},
		{"rollback state write fails", func(t *testing.T) upkeep.UpdateOptions { return upkeep.UpdateOptions{Rollback: true} }, stopped,
			func(t *testing.T, c *cli, home, dir string) {
				// The record stays readable, so the rollback gets past its checks and its
				// switch. A folder where the temp record goes makes only the write fail.
				if err := os.MkdirAll(releases.UpdateStatePath(home)+".tmp", 0o700); err != nil {
					t.Fatal(err)
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			serveTest(t, s, dir)
			clearHarnessEnv(t)
			home := t.TempDir()
			seedVersions(t, home, "0.1.3", "0.1.2", "0.1.1", "0.1.2", "0.1.3")
			c := &cli{Env: clienv.Env{Dir: dir}}
			if tc.breakIt != nil {
				tc.breakIt(t, c, home, dir)
			}
			opts := tc.opts(t)
			opts.Home, opts.Dir = home, dir
			seams := upkeep.UpdateSeams{DaemonRunning: tc.running, StopDaemon: func(string) error { return nil }}
			if _, err := upkeep.UpdateWith(&c.Env, context.Background(), opts, seams); err == nil {
				t.Fatal("the update did not fail")
			}
			for _, v := range []string{"0.1.1", "0.1.2", "0.1.3"} {
				if _, err := os.Stat(filepath.Join(releases.AppVersionsDir(home), v, "walkie")); err != nil {
					t.Errorf("version %s is gone: %v", v, err)
				}
			}
		})
	}
}

// A folder that will not go does not undo an update that already happened; the user is told
// which one is left.
func TestUpdateReportsAnOldVersionItCannotRemove(t *testing.T) {
	// Root can remove a read-only folder, so the folder this test locks would go anyway.
	if os.Geteuid() == 0 {
		t.Skip("root ignores folder permissions")
	}
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := wiringtest.HarnessHome(t, ".config/opencode")
	t.Setenv("HOME", home)
	seedVersions(t, home, "0.1.3", "0.1.2", "0.1.1", "0.1.2", "0.1.3")
	// A read-only folder inside 0.1.1 keeps its file, so 0.1.1 cannot be removed.
	locked := filepath.Join(releases.AppVersionsDir(home), "0.1.1", "locked")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	code, errText := runUpdateCommand(t, dir, "--bundle", updateBundle(t, "0.1.4", releases.CurrentTarget()))
	if code != 0 {
		t.Fatalf("update: exit %d: %s", code, errText)
	}
	if !strings.Contains(errText, "could not remove old version 0.1.1") {
		t.Fatalf("stderr %q does not name the folder that stayed", errText)
	}
	if _, err := os.Stat(filepath.Join(releases.AppVersionsDir(home), "0.1.2")); !os.IsNotExist(err) {
		t.Fatalf("0.1.2 should be gone even though 0.1.1 stayed: %v", err)
	}
}

// A switch whose record write fails used to leave the new binary running while the record
// named the old one, and the error said the update failed. The old version must come back,
// and the error must say which version runs.
func TestFailedRecordPutsTheOldVersionBack(t *testing.T) {
	cases := []struct {
		name      string
		opts      func(t *testing.T) upkeep.UpdateOptions
		dropOld   bool
		wantEntry string
		wantInErr string
	}{
		{"update", func(t *testing.T) upkeep.UpdateOptions {
			return upkeep.UpdateOptions{Bundle: updateBundle(t, "0.1.4", releases.CurrentTarget())}
		}, false,
			"binary 0.1.3", "could not record the switch to 0.1.4, so walkie 0.1.3 is back"},
		{"rollback", func(t *testing.T) upkeep.UpdateOptions { return upkeep.UpdateOptions{Rollback: true} }, false,
			"binary 0.1.3", "could not record the switch to 0.1.2, so walkie 0.1.3 is back"},
		{"update whose old version cannot come back", func(t *testing.T) upkeep.UpdateOptions {
			return upkeep.UpdateOptions{Bundle: updateBundle(t, "0.1.4", releases.CurrentTarget())}
		}, true,
			"binary 0.1.4", "putting 0.1.3 back failed too"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, dir := newTestServer(t)
			clearHarnessEnv(t)
			home := t.TempDir()
			seedVersions(t, home, "0.1.3", "0.1.2", "0.1.2", "0.1.3")
			entry := filepath.Join(home, ".local", "bin", "walkie")
			if err := os.MkdirAll(filepath.Dir(entry), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(entry, []byte("binary 0.1.3"), 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.dropOld {
				if err := os.Remove(filepath.Join(releases.AppVersionsDir(home), "0.1.3", "walkie")); err != nil {
					t.Fatal(err)
				}
			}
			// The record stays readable, but a folder where its temp file goes makes the write fail.
			if err := os.MkdirAll(releases.UpdateStatePath(home)+".tmp", 0o700); err != nil {
				t.Fatal(err)
			}
			opts := tc.opts(t)
			opts.Home, opts.Dir = home, dir
			seams := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}
			_, err := upkeep.UpdateWith(&clienv.Env{Dir: dir}, context.Background(), opts, seams)
			if err == nil || !strings.Contains(err.Error(), tc.wantInErr) {
				t.Fatalf("error %v, want it to say %q", err, tc.wantInErr)
			}
			if data, _ := os.ReadFile(entry); string(data) != tc.wantEntry {
				t.Fatalf("entry holds %q, want %q", data, tc.wantEntry)
			}
			if got := mustReadUpdateState(t, home); got != (releases.UpdateState{Current: "0.1.3", Previous: "0.1.2"}) {
				t.Fatalf("record changed to %+v", got)
			}
			if tc.dropOld && !strings.Contains(err.Error(), "walkie 0.1.4 is what runs now") {
				t.Fatalf("error %v does not say which version runs", err)
			}
		})
	}
}

// A first install has no old version to put back, so its failed record write keeps the plain
// error and claims nothing about a restore.
func TestFailedRecordOnFirstInstallKeepsItsError(t *testing.T) {
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	home := t.TempDir()
	// The record file is a folder, so the last step of the write cannot put the record there.
	if err := os.MkdirAll(releases.UpdateStatePath(home), 0o700); err != nil {
		t.Fatal(err)
	}
	seams := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}
	_, err := upkeep.UpdateWith(&clienv.Env{Dir: dir}, context.Background(), upkeep.UpdateOptions{Bundle: updateBundle(t, "0.1.4", releases.CurrentTarget()), Home: home, Dir: dir}, seams)
	if err == nil || !strings.Contains(err.Error(), "state.json") || strings.Contains(err.Error(), "could not record") {
		t.Fatalf("first install error %v, want the plain write error", err)
	}
}

// badStateHome is a home with two installed versions and a state.json that cannot be used.
// kind "invalid" holds broken JSON; "unreadable" makes state.json a folder, so reading fails
// with an error that is not "missing".
func badStateHome(t *testing.T, kind string) string {
	t.Helper()
	home := wiringtest.HarnessHome(t, ".claude")
	for _, v := range []string{"1.0.0", "2.0.0"} {
		wiringtest.WriteAsset(t, home, v, "walkie", "binary "+v)
		wiringtest.WriteAsset(t, home, v, "SKILL.md", "skill "+v+"\n")
	}
	path := releases.UpdateStatePath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	switch kind {
	case "invalid":
		if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
	case "unreadable":
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// A bad state.json must stop every caller that reads it, and no caller may remove a version.
func TestCorruptUpdateStateStopsEveryCaller(t *testing.T) {
	const want = "state.json is corrupt: move ~/.local/share/walkie/state.json aside, then run walkie install"
	for _, kind := range []string{"invalid", "unreadable"} {
		t.Run(kind, func(t *testing.T) {
			home := badStateHome(t, kind)
			if err := os.MkdirAll(filepath.Dir(wiring.ManifestPath(home)), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(wiring.ManifestPath(home), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			stopped := func(name string, err error) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("%s: error %v, want %q", name, err, want)
				}
			}
			before := upkeep.VersionsOnDisk(home)

			if _, err := releases.ReadUpdateState(home); err == nil || err.Error() != want {
				t.Fatalf("releases.ReadUpdateState: %v", err)
			}

			_, _, dir := newTestServer(t)
			clearHarnessEnv(t)
			c := &cli{Env: clienv.Env{Dir: dir}}
			seams := upkeep.UpdateSeams{DaemonRunning: func(string) bool { return false }, StopDaemon: func(string) error { return nil }}
			_, err := upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Bundle: updateBundle(t, "3.0.0", releases.CurrentTarget()), Home: home, Dir: dir}, seams)
			stopped("update", err)
			_, err = upkeep.UpdateWith(&c.Env, context.Background(), upkeep.UpdateOptions{Rollback: true, Home: home, Dir: dir}, seams)
			stopped("update --rollback", err)

			stopped("install", cmdline.InstallBundle(updateBundle(t, "3.0.0", releases.CurrentTarget()), home, "3.0.0"))

			_, err = upkeep.RollbackTarget(home)
			stopped("rollbackTarget", err)

			warnings := upkeep.RefreshFromCurrentVersion(context.Background(), home)
			if len(warnings) != 1 || !strings.Contains(warnings[0], want) {
				t.Fatalf("refreshFromCurrentVersion: %q, want one warning with %q", warnings, want)
			}

			// The newest folder holds the asset, but a bad record must not hand it out.
			if data, ok := wiring.VersionAsset(home, "SKILL.md"); ok {
				t.Fatalf("wiring.VersionAsset handed out %q from a guess", data)
			}

			_, err = wiring.SkillReferences(home)
			stopped("wiring.SkillReferences", err)
			_, _, err = wiring.InstallIntegrations(home, []string{"Claude Code"})
			stopped("wiring.InstallIntegrations", err)
			if _, statErr := os.Stat(filepath.Join(home, ".claude", "skills", "walkie", "SKILL.md")); !os.IsNotExist(statErr) {
				t.Fatalf("a bad record still let a skill file be written: %v", statErr)
			}

			if after := upkeep.VersionsOnDisk(home); !slices.Equal(before, after) {
				t.Fatalf("versions on disk changed from %v to %v", before, after)
			}
		})
	}
}

// A missing state.json is the only empty state: it is a first install, not a damaged one.
func TestMissingUpdateStateIsEmpty(t *testing.T) {
	home := badStateHome(t, "missing")
	state, err := releases.ReadUpdateState(home)
	if err != nil || state != (releases.UpdateState{}) {
		t.Fatalf("missing state: %+v, %v", state, err)
	}
}

// An empty name in the keep list means the record was lost; nothing may be removed then.
func TestPruneVersionsKeepsAllOnEmptyName(t *testing.T) {
	home := badStateHome(t, "missing")
	upkeep.PruneVersions(home, []string{"2.0.0", ""}, nil)
	if got := upkeep.VersionsOnDisk(home); !slices.Equal(got, []string{"1.0.0", "2.0.0"}) {
		t.Fatalf("versions on disk after a prune with an empty keep name: %v", got)
	}
}

// mustReadUpdateState reads a record the test itself wrote, so a failure is a test bug.
func mustReadUpdateState(t *testing.T, home string) releases.UpdateState {
	t.Helper()
	state, err := releases.ReadUpdateState(home)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestInstallBundleUndoesOnStateWriteFailure(t *testing.T) {
	home := t.TempDir()
	if err := cmdline.InstallBundle(updateBundleWithHelpers(t, "1.0.0", map[string]string{"walkie-transcribe": "helper 1"}), home, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	// A folder where the record's temp file goes makes the record write fail.
	if err := os.MkdirAll(releases.UpdateStatePath(home)+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	err := cmdline.InstallBundle(updateBundleWithHelpers(t, "2.0.0", map[string]string{"walkie-transcribe": "helper 2"}), home, "2.0.0")
	if err == nil || !strings.Contains(err.Error(), "could not record the switch to 2.0.0, so walkie 1.0.0 is back") {
		t.Fatalf("error %v, want it to say 1.0.0 is back", err)
	}
	bin := filepath.Join(home, ".local", "bin")
	mustHold(t, filepath.Join(bin, "walkie"), "binary 1.0.0")
	mustHold(t, filepath.Join(bin, "helpers", "walkie-transcribe"), "helper 1")
	if state := mustReadUpdateState(t, home); state.Current != "1.0.0" || state.Previous != "" {
		t.Fatalf("record changed to %+v", state)
	}
	mustMissing(t, filepath.Join(bin, ".walkie.tmp"), filepath.Join(bin, "helpers.old"), filepath.Join(bin, "helpers.new"))
}

func TestFailedBinaryRenameCleansUpAndKeepsOldHelpers(t *testing.T) {
	home := t.TempDir()
	if err := cmdline.InstallBundle(updateBundleWithHelpers(t, "1.0.0", map[string]string{"walkie-transcribe": "helper 1"}), home, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := upkeep.PlaceVersion(updateBundleWithHelpers(t, "2.0.0", map[string]string{"walkie-transcribe": "helper 2"}), home, "2.0.0"); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, ".local", "bin")
	// A non-empty folder at the entry makes the last rename fail.
	entry := filepath.Join(bin, "walkie")
	if err := os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(entry, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := upkeep.ActivateVersion(home, "2.0.0", "1.0.0"); err == nil {
		t.Fatal("the switch should fail")
	}
	mustMissing(t, filepath.Join(bin, ".walkie.tmp"), filepath.Join(bin, "helpers.old"), filepath.Join(bin, "helpers.new"))
	mustHold(t, filepath.Join(bin, "helpers", "walkie-transcribe"), "helper 1")
}

func legacySkillHome(t *testing.T, shared bool) (string, string, string) {
	t.Helper()
	home := wiringtest.HarnessHome(t, ".codex", ".agents", ".config/opencode")
	old := filepath.Join(home, ".codex/skills/walkie/SKILL.md")
	dest := filepath.Join(home, ".agents/skills/walkie/SKILL.md")
	for path, body := range map[string]string{
		old: "old skill\n",
		filepath.Join(home, ".local/share/walkie/versions/2.0.0/SKILL.md"): "released skill\n",
		filepath.Join(filepath.Dir(old), "notes.txt"):                      "keep me\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	m := wiring.IntegrationManifest{Files: map[string]wiring.IntegrationEntry{
		old: {Harnesses: []string{"Codex"}, Digest: wiring.DigestOf("old skill\n")},
	}}
	if shared {
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, []byte("old shared skill\n"), 0600); err != nil {
			t.Fatal(err)
		}
		m.Files[dest] = wiring.IntegrationEntry{Harnesses: []string{"omp"}, Digest: wiring.DigestOf("old shared skill\n")}
	}
	if err := wiring.SaveIntegrationManifest(home, m); err != nil {
		t.Fatal(err)
	}
	return home, old, dest
}
