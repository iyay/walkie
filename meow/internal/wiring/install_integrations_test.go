package wiring

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"walkie/internal/releases"
	"walkie/internal/wiring/wiringtest"
)

func TestSharedSkillOwners(t *testing.T) {
	owners := []string{"Codex", "omp", "pi"}
	for mask := 1; mask < 8; mask++ {
		var selected []string
		for i, owner := range owners {
			if mask&(1<<i) != 0 {
				selected = append(selected, owner)
			}
		}
		t.Run(strings.Join(selected, "+"), func(t *testing.T) {
			home := wiringtest.HarnessHome(t, ".codex", ".agents")
			shared := filepath.Join(home, ".agents/skills/walkie/SKILL.md")
			for repeat := 0; repeat < 2; repeat++ {
				if _, _, err := InstallIntegrations(home, selected); err != nil {
					t.Fatal(err)
				}
				manifest, err := ReadIntegrationManifest(home)
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Join(manifest.Files[shared].Harnesses, ","); got != strings.Join(selected, ",") {
					t.Fatalf("shared owners = %q, want %v", got, selected)
				}
				if _, err := os.Stat(shared); err != nil {
					t.Fatalf("shared skill unavailable: %v", err)
				}
				if _, err := os.Stat(filepath.Join(home, ".codex/skills/walkie/SKILL.md")); !os.IsNotExist(err) {
					t.Fatalf("duplicate Codex skill exists: %v", err)
				}
			}
		})
	}
}

func TestSharedSkillOwnerRemoval(t *testing.T) {
	owners := []string{"Codex", "omp", "pi"}
	for mask := 0; mask < 8; mask++ {
		var selected []string
		for i, owner := range owners {
			if mask&(1<<i) != 0 {
				selected = append(selected, owner)
			}
		}
		t.Run(strings.Join(selected, "+"), func(t *testing.T) {
			home := wiringtest.HarnessHome(t, ".codex", ".agents", ".config/opencode")
			if _, _, err := InstallIntegrations(home, owners); err != nil {
				t.Fatal(err)
			}
			remaining := append([]string(nil), selected...)
			if len(remaining) == 0 {
				remaining = []string{"Claude Code"}
			}
			if _, _, err := InstallIntegrations(home, remaining); err != nil {
				t.Fatal(err)
			}
			shared := filepath.Join(home, ".agents/skills/walkie/SKILL.md")
			_, err := os.Stat(shared)
			if len(selected) == 0 {
				if !os.IsNotExist(err) {
					t.Fatalf("skill remains with no owners: %v", err)
				}
			} else if err != nil {
				t.Fatalf("remaining owners lost their skill: %v", err)
			}
		})
	}
}

func TestIntegrationInstallWritesOnlyWhatIsSelected(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".claude", ".codex", ".config/opencode")
	// Detection is the folders that exist, and only those.
	found := strings.Join(DetectHarnesses(home), ",")
	if found != "Claude Code,Codex,OpenCode" {
		t.Fatalf("detected %q", found)
	}
	// An unrelated setting in a harness folder is none of walkie's business.
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.WriteFile(settings, []byte(`{"theme":"dark"}`), 0600); err != nil {
		t.Fatal(err)
	}
	written, removed, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	// Claude Code's skill and seven hooks, plus OpenCode's shared skill and plugin.
	if len(removed) != 0 || len(written) != 10 {
		t.Fatalf("written %v removed %v", written, removed)
	}
	skill := filepath.Join(home, ".claude", "skills", "walkie", "SKILL.md")
	if _, err := os.Stat(skill); err != nil {
		t.Fatalf("the Claude Code skill was not written: %v", err)
	}
	plugin := filepath.Join(home, ".config", "opencode", "plugins", "walkie.ts")
	if _, err := os.Stat(plugin); err != nil {
		t.Fatalf("the OpenCode plugin was not written: %v", err)
	}
	// Nothing went into a harness that was not selected.
	if _, err := os.Stat(filepath.Join(home, ".codex", "skills")); !os.IsNotExist(err) {
		t.Fatalf("Codex was touched although not selected: %v", err)
	}
	if data, err := os.ReadFile(settings); err != nil || string(data) != `{"theme":"dark"}` {
		t.Fatalf("an unrelated setting changed: %q %v", data, err)
	}

	// A repeat install writes the same bytes and changes nothing.
	before := wiringtest.ReadTextOrEmpty(t, skill)
	written, removed, err = InstallIntegrations(home, []string{"Claude Code", "OpenCode"})
	if err != nil || len(written) != 10 || len(removed) != 0 {
		t.Fatalf("second install: written %v removed %v err %v", written, removed, err)
	}
	if after := wiringtest.ReadTextOrEmpty(t, skill); after != before {
		t.Fatalf("a repeat install changed the skill")
	}
}

func TestIntegrationInstallKeepsSharedFilesAndEdits(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".agents", ".config/opencode")
	// omp and pi share one skill folder: selecting one installs it for both.
	if _, _, err := InstallIntegrations(home, []string{"omp"}); err != nil {
		t.Fatalf("install omp: %v", err)
	}
	shared := filepath.Join(home, ".agents", "skills", "walkie", "SKILL.md")
	if _, err := os.Stat(shared); err != nil {
		t.Fatalf("the shared skill was not written: %v", err)
	}
	// Unselecting omp while pi is selected keeps the shared file. Only omp's own extension goes.
	_, removed, err := InstallIntegrations(home, []string{"pi"})
	if err != nil {
		t.Fatalf("switch to pi: %v", err)
	}
	if len(removed) != 1 || removed[0] != filepath.Join(home, ".omp", "agent", "extensions", "walkie.ts") {
		t.Fatalf("a shared file was removed, or the omp extension stayed: %v", removed)
	}
	if _, err := os.Stat(shared); err != nil {
		t.Fatalf("the shared skill is gone: %v", err)
	}
	// Unselecting both removes it.
	_, removed, err = InstallIntegrations(home, []string{"Claude Code"})
	if err != nil {
		t.Fatalf("switch to Claude Code: %v", err)
	}
	if !contains(removed, shared) {
		t.Fatalf("the shared skill was not removed: %v", removed)
	}
	// A file someone edited is no longer walkie's, so it stays.
	if _, _, err := InstallIntegrations(home, []string{"pi"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shared, []byte("edited by hand\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, removed, err = InstallIntegrations(home, []string{"Claude Code"})
	if err != nil {
		t.Fatalf("switch away from an edited file: %v", err)
	}
	if contains(removed, shared) {
		t.Fatalf("an edited file was removed: %v", removed)
	}
	if _, err := os.Stat(shared); err != nil {
		t.Fatalf("an edited file must stay: %v", err)
	}
}

func TestIntegrationInstallRefusesAmbiguousOwnership(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".claude")
	// Something already sits where walkie would write, and walkie did not put it there.
	skill := filepath.Join(home, ".claude", "skills", "walkie", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte("someone else's skill\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code"}); err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("ambiguous ownership: %v", err)
	}
	if data := wiringtest.ReadTextOrEmpty(t, skill); data != "someone else's skill\n" {
		t.Fatalf("the foreign file was changed: %q", data)
	}
	// An unknown harness and an empty selection are refused before any write.
	if _, _, err := InstallIntegrations(home, []string{"Hermes"}); err == nil {
		t.Fatal("an unknown harness must be refused")
	}
	if _, _, err := InstallIntegrations(home, nil); err == nil {
		t.Fatal("an empty selection must be refused")
	}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func TestIntegrationInstallUsesTheReleaseAssets(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".config/opencode")
	// An installed version carries the real plugin; the installer writes those bytes, not a
	// placeholder.
	version := filepath.Join(releases.AppVersionsDir(home), "1.0.0", "integrations", "opencode")
	if err := os.MkdirAll(version, 0700); err != nil {
		t.Fatal(err)
	}
	plugin := "export default Plugin.define({ id: \"walkie\" })\n"
	if err := os.WriteFile(filepath.Join(version, "walkie.ts"), []byte(plugin), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"OpenCode"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	written := filepath.Join(home, ".config", "opencode", "plugins", "walkie.ts")
	if data, err := os.ReadFile(written); err != nil || string(data) != plugin {
		t.Fatalf("written plugin %q %v, want the release asset", data, err)
	}
	// An edited file is refused on reinstall, the same rule removal uses.
	if err := os.WriteFile(written, []byte("edited\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"OpenCode"}); err == nil || !strings.Contains(err.Error(), "edited") {
		t.Fatalf("edited file: %v", err)
	}
}

func TestIntegrationInstallHookIsExecutable(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".claude")
	if _, _, err := InstallIntegrations(home, []string{"Claude Code"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	hook := filepath.Join(home, ".claude", "hooks", "walkie-ask-guard.sh")
	st, err := os.Stat(hook)
	if err != nil {
		t.Fatalf("the hook was not installed: %v", err)
	}
	// A harness runs the hook itself: a file only its owner can read is never run.
	if st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("the hook is not executable: %v", st.Mode())
	}
	// Unselecting the harness removes both of its files.
	_, removed, err := InstallIntegrations(home, []string{"OpenCode"})
	if err != nil {
		t.Fatalf("switch: %v", err)
	}
	if !contains(removed, hook) {
		t.Fatalf("the hook was not removed: %v", removed)
	}
}

func TestIntegrationInstallFollowsTheCurrentVersion(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".config/opencode")
	// 1.9.0 is current after a rollback; a newer 2.0.0 folder is still on disk.
	for _, v := range []string{"1.9.0", "2.0.0"} {
		dir := filepath.Join(releases.AppVersionsDir(home), v, "integrations", "opencode")
		os.MkdirAll(dir, 0700)
		os.WriteFile(filepath.Join(dir, "walkie.ts"), []byte("plugin "+v+"\n"), 0600)
	}
	if err := releases.WriteUpdateState(home, releases.UpdateState{Current: "1.9.0", Previous: "2.0.0"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"OpenCode"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	written := filepath.Join(home, ".config", "opencode", "plugins", "walkie.ts")
	if data, _ := os.ReadFile(written); string(data) != "plugin 1.9.0\n" {
		t.Fatalf("plugin %q, want the current version's", data)
	}
}

// releaseWith puts one version folder on disk with the hook and the plugin it ships, and
// returns the bytes it wrote for each.
func releaseWith(t *testing.T, home, version string) (hook, plugin string) {
	t.Helper()
	hook = "#!/bin/sh\n# hook " + version + "\n"
	plugin = "plugin " + version + "\n"
	for rel, body := range map[string]string{
		"integrations/claude/walkie-ask-guard.sh":        hook,
		"integrations/claude/walkie-watch-guard.sh":      "#!/bin/sh\n# watch guard " + version + "\n",
		"integrations/claude/walkie-resume-hint.sh":      "#!/bin/sh\n# resume hint " + version + "\n",
		"integrations/claude/walkie-channel-hint.sh":     "#!/bin/sh\n# channel hint " + version + "\n",
		"integrations/claude/walkie-permission-guard.sh": "#!/bin/sh\n# permission guard " + version + "\n",
		"integrations/claude/walkie-harness-event.sh":    "#!/bin/sh\n# harness event " + version + "\n",
		"integrations/claude/walkie-skill-seen.sh":       "#!/bin/sh\n# skill seen " + version + "\n",
		"integrations/opencode/walkie.ts":                plugin,
		"integrations/pi/walkie.ts":                      "export default function pi() {} // " + version + "\n",
		// A release carries the whole skill too, so a refresh has nothing to leave behind.
		"SKILL.md": "---\nname: walkie\n---\n\n# skill " + version + "\n",
	} {
		path := filepath.Join(releases.AppVersionsDir(home), version, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return hook, plugin
}

// installedThenUpdated is a home where Claude Code and OpenCode were installed from 1.0.0
// and the running version has since moved to 2.0.0.
func installedThenUpdated(t *testing.T) (home, hookPath, pluginPath, newHook, newPlugin string) {
	t.Helper()
	home = wiringtest.HarnessHome(t, ".claude", ".config/opencode")
	releaseWith(t, home, "1.0.0")
	if err := releases.WriteUpdateState(home, releases.UpdateState{Current: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	newHook, newPlugin = releaseWith(t, home, "2.0.0")
	if err := releases.WriteUpdateState(home, releases.UpdateState{Current: "2.0.0", Previous: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	hookPath = filepath.Join(home, ".claude", "hooks", "walkie-ask-guard.sh")
	pluginPath = filepath.Join(home, ".config", "opencode", "plugins", "walkie.ts")
	return
}

func TestIntegrationRefreshWithoutAManifestWritesNothing(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".claude", ".config/opencode")
	releaseWith(t, home, "1.0.0")
	if err := releases.WriteUpdateState(home, releases.UpdateState{Current: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if warnings := RefreshIntegrations(home); len(warnings) != 0 {
		t.Fatalf("warnings %v, want none", warnings)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "hooks")); !os.IsNotExist(err) {
		t.Fatalf("the refresh wrote a hook folder without any install: %v", err)
	}
	if _, err := os.Stat(ManifestPath(home)); !os.IsNotExist(err) {
		t.Fatalf("the refresh wrote a manifest without any install: %v", err)
	}
}

func TestIntegrationRefreshRewritesEveryCleanFile(t *testing.T) {
	home, hookPath, pluginPath, newHook, newPlugin := installedThenUpdated(t)
	if warnings := RefreshIntegrations(home); len(warnings) != 0 {
		t.Fatalf("warnings %v, want none", warnings)
	}
	if got := wiringtest.ReadTextOrEmpty(t, hookPath); got != newHook {
		t.Fatalf("hook %q, want the current version's", got)
	}
	if got := wiringtest.ReadTextOrEmpty(t, pluginPath); got != newPlugin {
		t.Fatalf("plugin %q, want the current version's", got)
	}
	if st, err := os.Stat(hookPath); err != nil || st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("the refreshed hook is not executable: %v %v", st, err)
	}
	// The record holds the new bytes, so a later install sees a file walkie still owns.
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Files[hookPath].Digest != DigestOf(newHook) || manifest.Files[pluginPath].Digest != DigestOf(newPlugin) {
		t.Fatalf("the record still holds the old digests: %v", manifest.Files)
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err != nil {
		t.Fatalf("install after refresh: %v", err)
	}
}

func TestIntegrationRefreshSkipsAnEditedFileAndKeepsGoing(t *testing.T) {
	home, hookPath, pluginPath, _, newPlugin := installedThenUpdated(t)
	if err := os.WriteFile(hookPath, []byte("my own hook\n"), 0700); err != nil {
		t.Fatal(err)
	}
	warnings := RefreshIntegrations(home)
	if got := wiringtest.ReadTextOrEmpty(t, hookPath); got != "my own hook\n" {
		t.Fatalf("the edited hook was overwritten: %q", got)
	}
	if got := wiringtest.ReadTextOrEmpty(t, pluginPath); got != newPlugin {
		t.Fatalf("the clean plugin was not refreshed: %q", got)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], hookPath) ||
		!strings.Contains(warnings[0], "remove or restore") || !strings.Contains(warnings[0], "walkie install") {
		t.Fatalf("warnings %v, want one naming the hook with the remove-or-restore advice", warnings)
	}
}

func TestIntegrationRefreshSkipsAPathWalkieNeverInstalled(t *testing.T) {
	home, hookPath, pluginPath, _, newPlugin := installedThenUpdated(t)
	// Drop the hook from the record: the file is still there, but walkie has no claim on it.
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		t.Fatal(err)
	}
	delete(manifest.Files, hookPath)
	if err := SaveIntegrationManifest(home, manifest); err != nil {
		t.Fatal(err)
	}
	oldHook := wiringtest.ReadTextOrEmpty(t, hookPath)
	warnings := RefreshIntegrations(home)
	if got := wiringtest.ReadTextOrEmpty(t, hookPath); got != oldHook {
		t.Fatalf("a file walkie never installed was overwritten: %q", got)
	}
	if got := wiringtest.ReadTextOrEmpty(t, pluginPath); got != newPlugin {
		t.Fatalf("the plugin was not refreshed: %q", got)
	}
	// The edited-file wording also says remove or restore, so the exact words matter here.
	if len(warnings) != 1 || !strings.Contains(warnings[0], hookPath) ||
		!strings.Contains(warnings[0], "was not installed by walkie") ||
		strings.Contains(warnings[0], "was edited") ||
		!strings.Contains(warnings[0], "remove or restore") || !strings.Contains(warnings[0], "walkie install") {
		t.Fatalf("warnings %v, want one naming the hook as not installed by walkie", warnings)
	}
}

// forgetIntegration drops a path from walkie's record and from disk, so the home looks like
// one installed by a version that did not carry that file yet.
func forgetIntegration(t *testing.T, home, path string) {
	t.Helper()
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		t.Fatal(err)
	}
	delete(manifest.Files, path)
	if err := SaveIntegrationManifest(home, manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationRefreshWritesAHookTheNewVersionBrings(t *testing.T) {
	home, _, _, _, _ := installedThenUpdated(t)
	// The user installed before this hook existed: walkie has no record of it and no file.
	skillSeen := filepath.Join(home, ".claude", "hooks", "walkie-skill-seen.sh")
	forgetIntegration(t, home, skillSeen)
	// This home has no settings file, so the only line is the one about wiring the hook.
	if warnings := RefreshIntegrations(home); len(warnings) != 1 || !strings.Contains(warnings[0], "walkie install") {
		t.Fatalf("warnings %v, want only the line that says to wire the new hook", warnings)
	}
	if got := wiringtest.ReadTextOrEmpty(t, skillSeen); got != "#!/bin/sh\n# skill seen 2.0.0\n" {
		t.Fatalf("new hook %q, want the current version's", got)
	}
	if st, err := os.Stat(skillSeen); err != nil || st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("the new hook is not executable: %v %v", st, err)
	}
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		t.Fatal(err)
	}
	if entry, ok := manifest.Files[skillSeen]; !ok || strings.Join(entry.Harnesses, ",") != "Claude Code" {
		t.Fatalf("the record does not own the new hook for Claude Code: %+v %v", entry, ok)
	}
	// A harness the user never installed gets no hook from a refresh.
	if _, err := os.Stat(filepath.Join(home, ".codex", "hooks", "walkie-ask-guard.sh")); !os.IsNotExist(err) {
		t.Fatalf("the refresh wrote a hook for a harness that was never installed: %v", err)
	}
}

func TestIntegrationRefreshDoesNotCreateAPathWalkieNeverInstalled(t *testing.T) {
	home, _, pluginPath, _, _ := installedThenUpdated(t)
	// The plugin is not a hook, so a refresh that has no record of it does not bring it back.
	forgetIntegration(t, home, pluginPath)
	warnings := RefreshIntegrations(home)
	if _, err := os.Stat(pluginPath); !os.IsNotExist(err) {
		t.Fatalf("the refresh created a file walkie never installed: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings %v, want none for an absent unknown path", warnings)
	}
}

func TestIntegrationRefreshLeavesAFileTheCurrentVersionDoesNotCarry(t *testing.T) {
	home, hookPath, pluginPath, _, newPlugin := installedThenUpdated(t)
	oldHook := wiringtest.ReadTextOrEmpty(t, hookPath)
	// 2.0.0 ships the plugin but no longer ships the hook. The hook sorts before the plugin,
	// so the plugin proves the refresh went on after the missing file.
	if err := os.Remove(filepath.Join(releases.AppVersionsDir(home), "2.0.0", "integrations", "claude", "walkie-ask-guard.sh")); err != nil {
		t.Fatal(err)
	}
	warnings := RefreshIntegrations(home)
	got := wiringtest.ReadTextOrEmpty(t, hookPath)
	if got != oldHook || got == hookStub {
		t.Fatalf("hook %q, want it left as it was (not the built-in stub)", got)
	}
	if plugin := wiringtest.ReadTextOrEmpty(t, pluginPath); plugin != newPlugin {
		t.Fatalf("the plugin was not refreshed after the missing file: %q", plugin)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], hookPath) {
		t.Fatalf("warnings %v, want one naming the hook", warnings)
	}
}

func TestIntegrationRefreshNamesAWriteThatFailsAndKeepsGoing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write into a read-only folder")
	}
	home, hookPath, pluginPath, _, newPlugin := installedThenUpdated(t)
	// The hook file is gone and its folder cannot be written, so the refresh cannot put it
	// back. The hook sorts before the plugin, so the plugin proves the refresh went on.
	if err := os.Remove(hookPath); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(hookPath)
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0700) })
	warnings := RefreshIntegrations(home)
	if plugin := wiringtest.ReadTextOrEmpty(t, pluginPath); plugin != newPlugin {
		t.Fatalf("the plugin was not refreshed after the failed write: %q", plugin)
	}
	// The folder holds seven hooks and none can be written, so each gets its own warning.
	if len(warnings) != 7 || !strings.Contains(strings.Join(warnings, "\n"), hookPath) {
		t.Fatalf("warnings %v, want one per hook, one naming the ask guard", warnings)
	}
	for _, w := range warnings {
		if !strings.Contains(w, "walkie install") {
			t.Fatalf("warning %q lacks the walkie install advice", w)
		}
	}
}

func TestIntegrationWriteUndoesAFileWhenTheRecordCannotBeSaved(t *testing.T) {
	home, hookPath, pluginPath, _, _ := installedThenUpdated(t)
	oldHook, oldPlugin := wiringtest.ReadTextOrEmpty(t, hookPath), wiringtest.ReadTextOrEmpty(t, pluginPath)
	// The record cannot be saved, so every file is written and then its record fails.
	unblock := wiringtest.BlockRecordSave(t, ManifestPath(home))
	if warnings := RefreshIntegrations(home); len(warnings) == 0 {
		t.Fatal("a record that cannot be saved gave no warning")
	}
	if hook, plugin := wiringtest.ReadTextOrEmpty(t, hookPath), wiringtest.ReadTextOrEmpty(t, pluginPath); hook != oldHook || plugin != oldPlugin {
		t.Fatalf("a file the record does not describe was left: hook %q plugin %q", hook, plugin)
	}
	// With the record writable again, an install is not refused as an edit.
	unblock()
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err != nil {
		t.Fatalf("install after a failed record save: %v", err)
	}
}

// killedAfterRename runs one write that stops right after its rename, the way a process
// killed there would: the new file is in place and the record was never saved.
func killedAfterRename(t *testing.T, home string, w integrationWrite) {
	t.Helper()
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		t.Fatal(err)
	}
	saved := RenameFile
	t.Cleanup(func() { RenameFile = saved })
	RenameFile = func(from, to string) error {
		if err := saved(from, to); err != nil {
			return err
		}
		panic("killed")
	}
	func() {
		defer func() { recover() }()
		writeIntegration(home, &manifest, w)
	}()
	RenameFile = saved
	// A write that was refused never reached its rename, so it was not killed there.
	if got := wiringtest.ReadTextOrEmpty(t, w.Path); got != w.Content {
		t.Fatalf("the write did not reach its rename: %s holds %q", w.Path, got)
	}
}

func TestIntegrationWriteKilledAfterItsRenameIsSettledNextTime(t *testing.T) {
	home, hookPath, _, _, _ := installedThenUpdated(t)
	newHook := "#!/bin/sh\n# written just before the kill\n"
	killedAfterRename(t, home, integrationWrite{Path: hookPath, Content: newHook, Harnesses: []string{"Claude Code"}})
	if hook := wiringtest.ReadTextOrEmpty(t, hookPath); hook != newHook {
		t.Fatalf("the killed write did not reach its rename: %q", hook)
	}
	// Settling records the bytes walkie wrote, under the harnesses the journal names.
	SettlePending(home)
	if _, err := os.Stat(pendingPath(home)); !os.IsNotExist(err) {
		t.Fatalf("the journal was not removed once settled: %v", err)
	}
	recorded, _ := ReadIntegrationManifest(home)
	if e := recorded.Files[hookPath]; e.Digest != DigestOf(newHook) || strings.Join(e.Harnesses, ",") != "Claude Code" {
		t.Fatalf("settled entry %+v", e)
	}
	// So the next refresh does not call the file edited.
	killedAfterRename(t, home, integrationWrite{Path: hookPath, Content: newHook + "# once more\n", Harnesses: []string{"Claude Code"}})
	for _, warning := range RefreshIntegrations(home) {
		if strings.Contains(warning, hookPath) {
			t.Fatalf("a file walkie wrote was called someone else's: %s", warning)
		}
	}
	// The same holds for an install.
	killedAfterRename(t, home, integrationWrite{Path: hookPath, Content: newHook + "# again\n", Harnesses: []string{"Claude Code"}})
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err != nil {
		t.Fatalf("install after a killed write: %v", err)
	}
}

func TestIntegrationJournalNeverClaimsAFileWalkieDidNotWrite(t *testing.T) {
	home, hookPath, _, _, _ := installedThenUpdated(t)
	killedAfterRename(t, home, integrationWrite{Path: hookPath, Content: "#!/bin/sh\n# walkie\n", Harnesses: []string{"Claude Code"}})
	// The user changed the file after the kill: the journal's digest no longer fits.
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\n# mine\n"), 0755); err != nil {
		t.Fatal(err)
	}
	before, _ := ReadIntegrationManifest(home)
	SettlePending(home)
	after, _ := ReadIntegrationManifest(home)
	if after.Files[hookPath].Digest != before.Files[hookPath].Digest {
		t.Fatal("a journal that does not fit the file changed the record")
	}
	if _, err := os.Stat(pendingPath(home)); !os.IsNotExist(err) {
		t.Fatalf("a journal that does not fit was kept: %v", err)
	}
	if warnings := RefreshIntegrations(home); !strings.Contains(strings.Join(warnings, "\n"), "was edited") {
		t.Fatalf("the user's file must still be called edited: %v", warnings)
	}
}

func TestIntegrationJournalKeptForLaterSurvivesTheRestOfTheRun(t *testing.T) {
	home, hookPath, _, _, _ := installedThenUpdated(t)
	newHook := "#!/bin/sh\n# walkie\n"
	killedAfterRename(t, home, integrationWrite{Path: hookPath, Content: newHook, Harnesses: []string{"Claude Code"}})
	// The record cannot be saved, so the journal must wait, while the refresh goes on to
	// the other files.
	unblock := wiringtest.BlockRecordSave(t, ManifestPath(home))
	RefreshIntegrations(home)
	data, err := os.ReadFile(pendingPath(home))
	if err != nil || !strings.Contains(string(data), hookPath) {
		t.Fatalf("the journal kept for later was lost in the same run: %q %v", data, err)
	}
	unblock()
	for _, warning := range RefreshIntegrations(home) {
		if strings.Contains(warning, hookPath) {
			t.Fatalf("a file walkie wrote was called someone else's: %s", warning)
		}
	}
}

func TestIntegrationJournalNeverOwnsAPathOutsideItsHarnesses(t *testing.T) {
	home, _, _, _, _ := installedThenUpdated(t)
	bashrc := filepath.Join(home, ".bashrc")
	body := "export PATH=$PATH:/opt/bin\n"
	if err := os.WriteFile(bashrc, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if err := WritePending(home, PendingWrite{Path: bashrc, Harnesses: []string{"Codex"}, Digest: DigestOf(body)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(bashrc); string(data) != body {
		t.Fatalf("a journal made walkie touch a file it never installs: %q", data)
	}
	if recorded, _ := ReadIntegrationManifest(home); recorded.Files[bashrc].Digest != "" {
		t.Fatal("a journal made walkie record a file it never installs")
	}
}

func TestIntegrationJournalWithAnUnknownHarnessStillSettles(t *testing.T) {
	home, hookPath, _, _, _ := installedThenUpdated(t)
	// A newer version knew a harness this one does not, and its name rode along.
	newHook := "#!/bin/sh\n# walkie\n"
	killedAfterRename(t, home, integrationWrite{Path: hookPath, Content: newHook, Harnesses: []string{"Claude Code", "Gemini"}})
	SettlePending(home)
	if recorded, _ := ReadIntegrationManifest(home); recorded.Files[hookPath].Digest != DigestOf(newHook) {
		t.Fatal("a journal that also names an unknown harness was not recorded")
	}
	// A journal that names only unknown harnesses has nothing walkie owns: it goes, and
	// install is not held up.
	if err := WritePending(home, PendingWrite{Path: hookPath, Harnesses: []string{"Gemini"}, Digest: DigestOf(newHook)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err != nil {
		t.Fatalf("install after a journal of unknown harnesses: %v", err)
	}
	if _, err := os.Stat(pendingPath(home)); !os.IsNotExist(err) {
		t.Fatalf("a journal of unknown harnesses was kept: %v", err)
	}
}

func TestIntegrationJournalThatCannotBeReadIsDropped(t *testing.T) {
	home, _, _, _, _ := installedThenUpdated(t)
	// A folder where the journal should be can never be read as one.
	if err := os.Mkdir(pendingPath(home), 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err != nil {
		t.Fatalf("an unreadable journal held up install: %v", err)
	}
	if _, err := os.Stat(pendingPath(home)); !os.IsNotExist(err) {
		t.Fatalf("an unreadable journal was kept: %v", err)
	}
}

func TestIntegrationJournalThatIsCutOffIsDropped(t *testing.T) {
	home, _, _, _, _ := installedThenUpdated(t)
	if err := os.WriteFile(pendingPath(home), []byte(`{"path":`), 0600); err != nil {
		t.Fatal(err)
	}
	SettlePending(home)
	if _, err := os.Stat(pendingPath(home)); !os.IsNotExist(err) {
		t.Fatalf("a cut-off journal was kept: %v", err)
	}
}

func TestIntegrationWriteRefusedInAStateFolderThatCannotBeWritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write into a read-only folder")
	}
	home, hookPath, _, _, _ := installedThenUpdated(t)
	old := wiringtest.ReadTextOrEmpty(t, hookPath)
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Dir(ManifestPath(home))
	if err := os.Chmod(state, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(state, 0700) })
	err = writeIntegration(home, &manifest, integrationWrite{Path: hookPath, Content: "#!/bin/sh\n# new\n"})
	if err == nil || !strings.Contains(err.Error(), hookPath) || !strings.Contains(err.Error(), "left as it was") {
		t.Fatalf("a write with no room for its journal: %v", err)
	}
	if hook := wiringtest.ReadTextOrEmpty(t, hookPath); hook != old {
		t.Fatalf("the hook changed though its journal could not be written: %q", hook)
	}
	entries, _ := os.ReadDir(filepath.Dir(hookPath))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("a refused write left %s behind", e.Name())
		}
	}
}

func TestIntegrationJournalWaitsWhileTheRecordIsUnreadable(t *testing.T) {
	home, hookPath, _, _, _ := installedThenUpdated(t)
	killedAfterRename(t, home, integrationWrite{Path: hookPath, Content: "#!/bin/sh\n# walkie\n", Harnesses: []string{"Claude Code"}})
	if err := os.WriteFile(ManifestPath(home), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	RefreshIntegrations(home)
	if _, err := os.Stat(pendingPath(home)); err != nil {
		t.Fatalf("the journal must wait until the record can be read: %v", err)
	}
}

func TestIntegrationWriteLeavesNoJournalWhenItEnds(t *testing.T) {
	home, hookPath, _, _, _ := installedThenUpdated(t)
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeIntegration(home, &manifest, integrationWrite{Path: hookPath, Content: "#!/bin/sh\n# clean\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pendingPath(home)); !os.IsNotExist(err) {
		t.Fatalf("a clean write left its journal: %v", err)
	}
	// A failed save whose undo works leaves nothing to settle either. The journal itself is
	// written beside the record, so only the record's own file is made unwritable here.
	wiringtest.BlockRecordSave(t, ManifestPath(home))
	if err := writeIntegration(home, &manifest, integrationWrite{Path: hookPath, Content: "#!/bin/sh\n# lost\n"}); err == nil {
		t.Fatal("a record that cannot be saved reported success")
	}
	if _, err := os.Stat(pendingPath(home)); !os.IsNotExist(err) {
		t.Fatalf("a failed save whose undo worked left its journal: %v", err)
	}
}

func TestIntegrationWriteRemovesOnlyItsOwnLeftoverTempFiles(t *testing.T) {
	home, hookPath, _, _, _ := installedThenUpdated(t)
	dir := filepath.Dir(hookPath)
	name := filepath.Base(hookPath)
	gone := []string{"." + name + ".tmp-123", "." + name + ".tmp-4567890"}
	kept := []string{"." + name + ".tmp-abc", "." + name + ".tmp-", ".other.sh.tmp-123", ".my-notes"}
	for _, f := range append(append([]string{}, gone...), kept...) {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("left\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// A folder with a temp file's name is not a temp file walkie made.
	folder := "." + name + ".tmp-55"
	if err := os.Mkdir(filepath.Join(dir, folder), 0700); err != nil {
		t.Fatal(err)
	}
	kept = append(kept, folder)
	// Nor is a link with such a name, and the file it points to stays too.
	link := "." + name + ".tmp-66"
	if err := os.Symlink(filepath.Join(dir, ".my-notes"), filepath.Join(dir, link)); err != nil {
		t.Fatal(err)
	}
	kept = append(kept, link)
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeIntegration(home, &manifest, integrationWrite{Path: hookPath, Content: "#!/bin/sh\n# new\n"}); err != nil {
		t.Fatal(err)
	}
	for _, f := range gone {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Fatalf("an old temp file of the hook is still there: %s", f)
		}
	}
	for _, f := range kept {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("a file that is not the hook's temp file was touched: %s: %v", f, err)
		}
	}
}

// holdIntegrationLock takes the integration lock the way another walkie would, through its
// own open of the lock file, and gives back the release.
func holdIntegrationLock(t *testing.T, home string) func() {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(integrationLockPath(home)), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(integrationLockPath(home), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	// No waiting: a lock an earlier call left held is a bug to report, not to wait out.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the integration lock was still held: %v", err)
	}
	// A test may let go from another goroutine while its cleanup also lets go, so the
	// release runs once.
	var once sync.Once
	release := func() {
		once.Do(func() {
			syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			f.Close()
		})
	}
	t.Cleanup(release)
	return release
}

func TestIntegrationWritesWaitForAnotherWalkie(t *testing.T) {
	home, hookPath, _, newHook, _ := installedThenUpdated(t)
	oldHook := wiringtest.ReadTextOrEmpty(t, hookPath)
	saved := integrationLockWait
	t.Cleanup(func() { integrationLockWait = saved })
	integrationLockWait = 100 * time.Millisecond
	release := holdIntegrationLock(t, home)
	busy := "another walkie is changing the integration files right now; try again in a moment"
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err == nil || err.Error() != busy {
		t.Fatalf("install while another walkie holds the lock: %v", err)
	}
	// The refresh runs inside walkie update, which cannot be run again to refresh, so its
	// warning sends the user to walkie install.
	if warnings := RefreshIntegrations(home); len(warnings) != 1 || !strings.Contains(warnings[0], busy) || !strings.Contains(warnings[0], "walkie install") {
		t.Fatalf("refresh while another walkie holds the lock: %v", warnings)
	}
	if hook := wiringtest.ReadTextOrEmpty(t, hookPath); hook != oldHook {
		t.Fatalf("a file changed while another walkie held the lock: %q", hook)
	}
	// Once the other walkie is done, both go ahead, and neither leaves the lock held.
	release()
	if warnings := RefreshIntegrations(home); len(warnings) != 0 {
		t.Fatalf("refresh after the lock was released: %v", warnings)
	}
	if hook := wiringtest.ReadTextOrEmpty(t, hookPath); hook != newHook {
		t.Fatalf("refresh did not write the hook: %q", hook)
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err != nil {
		t.Fatalf("install after a refresh: %v", err)
	}
	// An install that fails after taking the lock still lets it go: a hook walkie never
	// installed makes the plan refuse, then the hook is put back and install works.
	foreign := hookPath + ".mine"
	if err := os.Rename(hookPath, foreign); err != nil {
		t.Fatal(err)
	}
	recorded, _ := ReadIntegrationManifest(home)
	delete(recorded.Files, hookPath)
	if err := SaveIntegrationManifest(home, recorded); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\n# mine\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err == nil || !strings.Contains(err.Error(), "not installed by walkie") {
		t.Fatalf("install over a hook walkie never installed: %v", err)
	}
	if err := os.Remove(hookPath); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err != nil {
		t.Fatalf("install after a failed install: %v", err)
	}
	if st, err := os.Stat(integrationLockPath(home)); err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("lock file mode %v %v, want 0600", st.Mode(), err)
	}
}

func TestIntegrationWritesGoAheadOnceTheOtherWalkieIsDone(t *testing.T) {
	home, hookPath, _, newHook, _ := installedThenUpdated(t)
	saved := integrationLockWait
	t.Cleanup(func() { integrationLockWait = saved })
	integrationLockWait = 5 * time.Second
	release := holdIntegrationLock(t, home)
	// The other walkie finishes while this one waits, so this one goes ahead.
	go func() {
		time.Sleep(100 * time.Millisecond)
		release()
	}()
	if warnings := RefreshIntegrations(home); len(warnings) != 0 {
		t.Fatalf("refresh that waited for the lock: %v", warnings)
	}
	if hook := wiringtest.ReadTextOrEmpty(t, hookPath); hook != newHook {
		t.Fatalf("refresh did not write the hook after waiting: %q", hook)
	}
}

func TestIntegrationJournalWaitsForTheLockToo(t *testing.T) {
	home, hookPath, _, _, _ := installedThenUpdated(t)
	saved := integrationLockWait
	t.Cleanup(func() { integrationLockWait = saved })
	integrationLockWait = 100 * time.Millisecond
	newHook := "#!/bin/sh\n# walkie\n"
	killedAfterRename(t, home, integrationWrite{Path: hookPath, Content: newHook, Harnesses: []string{"Claude Code"}})
	before, _ := ReadIntegrationManifest(home)
	holdIntegrationLock(t, home)
	// The other walkie may be the one still writing this journal, so it is left alone.
	InstallIntegrations(home, []string{"Claude Code", "OpenCode"})
	RefreshIntegrations(home)
	if _, err := os.Stat(pendingPath(home)); err != nil {
		t.Fatalf("a journal was settled while another walkie held the lock: %v", err)
	}
	if after, _ := ReadIntegrationManifest(home); after.Files[hookPath].Digest != before.Files[hookPath].Digest {
		t.Fatal("the record changed while another walkie held the lock")
	}
}

func TestIntegrationWritesRefuseALockThatCannotBeTaken(t *testing.T) {
	home, hookPath, _, _, _ := installedThenUpdated(t)
	oldHook := wiringtest.ReadTextOrEmpty(t, hookPath)
	// A folder where the lock file should be can never be opened as one. The setup's install
	// made the lock file, so it goes first.
	if err := os.Remove(integrationLockPath(home)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(integrationLockPath(home), 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err == nil || !strings.Contains(err.Error(), integrationLockPath(home)) {
		t.Fatalf("install with a lock that cannot be taken: %v", err)
	}
	if warnings := RefreshIntegrations(home); len(warnings) != 1 || !strings.Contains(warnings[0], integrationLockPath(home)) {
		t.Fatalf("refresh with a lock that cannot be taken: %v", warnings)
	}
	if hook := wiringtest.ReadTextOrEmpty(t, hookPath); hook != oldHook {
		t.Fatalf("a file changed without the lock: %q", hook)
	}
}

func TestIntegrationWriteNeverLeavesHalfAFile(t *testing.T) {
	home, hookPath, _, _, _ := installedThenUpdated(t)
	oldHook := wiringtest.ReadTextOrEmpty(t, hookPath)
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		t.Fatal(err)
	}
	saved := RenameFile
	t.Cleanup(func() { RenameFile = saved })
	// The last step fails: the temp file is written but never moved over the hook.
	RenameFile = func(string, string) error { return errors.New("cut") }
	w := integrationWrite{Path: hookPath, Content: "#!/bin/sh\n# new\n", Harnesses: []string{"Claude Code"}}
	if err := writeIntegration(home, &manifest, w); err == nil {
		t.Fatal("a cut write reported success")
	}
	if hook := wiringtest.ReadTextOrEmpty(t, hookPath); hook != oldHook {
		t.Fatalf("a cut write changed the hook: %q", hook)
	}
	if _, err := os.Stat(pendingPath(home)); !os.IsNotExist(err) {
		t.Fatalf("a write cut before its rename left its journal: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Dir(hookPath))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("a cut write left %s behind", e.Name())
		}
	}
	// With the rename working, a later install is not refused, the hook keeps its run bit,
	// anything else is private to the user, and each file is recorded as it is on disk.
	RenameFile = saved
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err != nil {
		t.Fatalf("install after a cut write: %v", err)
	}
	plugin := filepath.Join(home, ".config", "opencode", "plugins", "walkie.ts")
	for path, mode := range map[string]os.FileMode{hookPath: 0755, plugin: 0600} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != mode {
			t.Fatalf("%s mode %v %v, want %v", path, st.Mode(), err, mode)
		}
	}
	recorded, _ := ReadIntegrationManifest(home)
	for _, path := range []string{hookPath, plugin} {
		if recorded.Files[path].Digest != DigestOf(wiringtest.ReadTextOrEmpty(t, path)) {
			t.Fatalf("%s is not recorded as it is on disk", path)
		}
	}
}

func TestIntegrationWriteKeepsTheRecordTrueForAFileItPutBack(t *testing.T) {
	home, hookPath, pluginPath, _, _ := installedThenUpdated(t)
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		t.Fatal(err)
	}
	unblock := wiringtest.BlockRecordSave(t, ManifestPath(home))
	// The hook's record fails to save, so the hook goes back to its old bytes.
	if err := writeIntegration(home, &manifest, integrationWrite{Path: hookPath, Content: "#!/bin/sh\n# new\n", Harnesses: []string{"Claude Code"}}); err == nil {
		t.Fatal("a record that cannot be saved reported success")
	}
	// The next file's record saves, and it carries the hook's entry with it.
	unblock()
	if err := writeIntegration(home, &manifest, integrationWrite{Path: pluginPath, Content: "plugin new\n", Harnesses: []string{"OpenCode"}}); err != nil {
		t.Fatal(err)
	}
	recorded, _ := ReadIntegrationManifest(home)
	if recorded.Files[hookPath].Digest != DigestOf(wiringtest.ReadTextOrEmpty(t, hookPath)) {
		t.Fatal("the record names the hook bytes that were taken back, so install would call it edited")
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code", "OpenCode"}); err != nil {
		t.Fatalf("install after a put-back file: %v", err)
	}
}

func TestIntegrationWriteRemovesANewFileOrSaysWhenItCannotUndo(t *testing.T) {
	home, hookPath, _, _, _ := installedThenUpdated(t)
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		t.Fatal(err)
	}
	wiringtest.BlockRecordSave(t, ManifestPath(home))
	// A file that was not there before is taken away again.
	fresh := filepath.Join(filepath.Dir(hookPath), "walkie-new.sh")
	if err := writeIntegration(home, &manifest, integrationWrite{Path: fresh, Content: "x\n"}); err == nil || !strings.Contains(err.Error(), "left as it was") {
		t.Fatalf("new file, record not saved: %v", err)
	}
	if _, err := os.Stat(fresh); !os.IsNotExist(err) {
		t.Fatalf("a new file the record does not describe was kept: %v", err)
	}
	if _, ok := manifest.Files[fresh]; ok {
		t.Fatal("the record in memory still names the new file")
	}
	// Putting the old bytes back fails too: the error says to delete the file.
	saved := RenameFile
	t.Cleanup(func() { RenameFile = saved })
	calls := 0
	RenameFile = func(from, to string) error {
		if calls++; calls > 1 {
			return errors.New("cut")
		}
		return saved(from, to)
	}
	err = writeIntegration(home, &manifest, integrationWrite{Path: hookPath, Content: "#!/bin/sh\n# new\n"})
	if err == nil || !strings.Contains(err.Error(), hookPath) || !strings.Contains(err.Error(), "delete it") {
		t.Fatalf("an undo that fails must name the file and say to delete it: %v", err)
	}
	// The new bytes are still there, so the journal stays for the next run to record.
	if _, err := os.Stat(pendingPath(home)); err != nil {
		t.Fatalf("a failed undo dropped its journal: %v", err)
	}
}

func TestIntegrationRefreshNamesAFileItCannotRead(t *testing.T) {
	home, hookPath, pluginPath, _, newPlugin := installedThenUpdated(t)
	// A folder where the hook was: it exists, but it cannot be read as a file.
	if err := os.Remove(hookPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(hookPath, 0700); err != nil {
		t.Fatal(err)
	}
	warnings := RefreshIntegrations(home)
	if st, err := os.Stat(hookPath); err != nil || !st.IsDir() {
		t.Fatalf("the unreadable path was touched: %v %v", st, err)
	}
	if plugin := wiringtest.ReadTextOrEmpty(t, pluginPath); plugin != newPlugin {
		t.Fatalf("the plugin was not refreshed after the unreadable file: %q", plugin)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], hookPath) ||
		!strings.Contains(warnings[0], "could not be read") || !strings.Contains(warnings[0], "is a directory") ||
		strings.Contains(warnings[0], "was edited") ||
		!strings.Contains(warnings[0], "remove or restore") || !strings.Contains(warnings[0], "walkie install") {
		t.Fatalf("warnings %v, want one with its own read-error wording and the advice", warnings)
	}
}

func TestIntegrationRefreshSaysToRunInstallWhenTheRecordIsUnreadable(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".claude")
	if err := os.MkdirAll(filepath.Dir(ManifestPath(home)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ManifestPath(home), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	warnings := RefreshIntegrations(home)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "were not refreshed") ||
		!strings.Contains(warnings[0], "unexpected end of JSON input") ||
		!strings.Contains(warnings[0], "walkie install") {
		t.Fatalf("warnings %v, want one naming the problem and saying to run walkie install", warnings)
	}
}

func TestIntegrationInstallWritesTheReleasedSkill(t *testing.T) {
	// The release carries the whole SKILL.md, so a harness gets the real instructions, not a
	// stub whose watch call is wrong for Codex and omp.
	home := wiringtest.HarnessHome(t, ".claude")
	version := filepath.Join(releases.AppVersionsDir(home), "1.0.0")
	if err := os.MkdirAll(version, 0700); err != nil {
		t.Fatal(err)
	}
	skill := "---\nname: walkie\n---\n\n# The released skill\n"
	if err := os.WriteFile(filepath.Join(version, "SKILL.md"), []byte(skill), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	written := filepath.Join(home, ".claude", "skills", "walkie", "SKILL.md")
	if data, err := os.ReadFile(written); err != nil || string(data) != skill {
		t.Fatalf("written skill %q %v, want the release's SKILL.md", data, err)
	}
}

func TestInstallIntegrationsClaudeCodeGetsTheWatchHooks(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".claude")
	// A release carries the real guard; the resume and channel hints are missing from it on purpose, so
	// one run shows both the asset path and the stub path.
	wiringtest.WriteAsset(t, home, "1.0.0", "integrations/claude/walkie-watch-guard.sh", "#!/bin/sh\n# guard from the release\n")
	if _, _, err := InstallIntegrations(home, []string{"Claude Code"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	hooks := filepath.Join(home, ".claude", "hooks")
	guard := filepath.Join(hooks, "walkie-watch-guard.sh")
	hint := filepath.Join(hooks, "walkie-resume-hint.sh")
	channel := filepath.Join(hooks, "walkie-channel-hint.sh")
	if got := wiringtest.ReadTextOrEmpty(t, guard); got != "#!/bin/sh\n# guard from the release\n" {
		t.Fatalf("watch guard %q, want the release asset", got)
	}
	if got := wiringtest.ReadTextOrEmpty(t, hint); got != "#!/bin/sh\nexec walkie resume-hint\n" {
		t.Fatalf("resume hint %q, want the stub that runs walkie resume-hint", got)
	}
	if got := wiringtest.ReadTextOrEmpty(t, channel); got != "#!/bin/sh\nexec walkie channel-hint\n" {
		t.Fatalf("channel hint %q, want the stub that runs walkie channel-hint", got)
	}
	ask := filepath.Join(hooks, "walkie-ask-guard.sh")
	askStat, askErr := os.Stat(ask)
	if askErr != nil {
		t.Fatalf("the ask guard went missing: %v", askErr)
	}
	for _, path := range []string{guard, hint, channel} {
		// A harness runs a hook itself, so it must be executable, like the ask guard.
		st, err := os.Stat(path)
		if err != nil || st.Mode().Perm()&0o100 == 0 {
			t.Fatalf("%s is not an executable file: %v %v", path, st, err)
		}
		if st.Mode().Perm() != askStat.Mode().Perm() {
			t.Fatalf("%s has mode %v, want %v like the ask guard", path, st.Mode().Perm(), askStat.Mode().Perm())
		}
	}
	// Wiring a hook into settings.json is the user's job. The install never makes the file.
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("the install touched settings.json: %v", err)
	}
}

func TestInstallIntegrationsWatchGuardStubRunsTheMatchingCommand(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".claude")
	if _, _, err := InstallIntegrations(home, []string{"Claude Code"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	guard := wiringtest.ReadTextOrEmpty(t, filepath.Join(home, ".claude", "hooks", "walkie-watch-guard.sh"))
	if guard != "#!/bin/sh\nexec walkie watch-guard\n" {
		t.Fatalf("watch guard stub %q", guard)
	}
}

func TestInstallIntegrationsOmpKeepsItsOwnExtensionPath(t *testing.T) {
	extension := func(home string) string {
		return filepath.Join(home, ".omp", "agent", "extensions", "walkie.ts")
	}

	// pi alone: its own extension, and nothing under the omp folder.
	piHome := wiringtest.HarnessHome(t, ".agents")
	if _, _, err := InstallIntegrations(piHome, []string{"pi"}); err != nil {
		t.Fatalf("pi install: %v", err)
	}
	if _, err := os.Stat(filepath.Join(piHome, ".omp")); !os.IsNotExist(err) {
		t.Fatalf("pi got an omp folder: %v", err)
	}

	// omp and pi together: the extension is written once, from the release asset.
	home := wiringtest.HarnessHome(t, ".agents")
	wiringtest.WriteAsset(t, home, "1.0.0", "integrations/omp/walkie.ts", "export default function ext() {}\n")
	if _, _, err := InstallIntegrations(home, []string{"omp", "pi"}); err != nil {
		t.Fatalf("omp install: %v", err)
	}
	if got := wiringtest.ReadTextOrEmpty(t, extension(home)); got != "export default function ext() {}\n" {
		t.Fatalf("extension %q, want the release asset", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "walkie", "SKILL.md")); err != nil {
		t.Fatalf("the shared skill was not written: %v", err)
	}

	// Dropping omp takes the extension away and keeps the skill pi still needs.
	_, removed, err := InstallIntegrations(home, []string{"pi"})
	if err != nil {
		t.Fatalf("switch to pi: %v", err)
	}
	if !contains(removed, extension(home)) {
		t.Fatalf("the extension was not removed: %v", removed)
	}
	if _, err := os.Stat(extension(home)); !os.IsNotExist(err) {
		t.Fatalf("the extension is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "walkie", "SKILL.md")); err != nil {
		t.Fatalf("pi lost the shared skill: %v", err)
	}
}

func TestInstallIntegrationsOmpExtensionStandInWhenTheReleaseHasNone(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".agents")
	if _, _, err := InstallIntegrations(home, []string{"omp"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	got := wiringtest.ReadTextOrEmpty(t, filepath.Join(home, ".omp", "agent", "extensions", "walkie.ts"))
	// omp wants a default export that is a function, or it reports a bad extension on every start.
	if got != "// walkie for omp: see integrations/omp/walkie.ts in the release\nexport default function () {}\n" {
		t.Fatalf("extension %q, want the stand-in", got)
	}
}

func TestInstallIntegrationsPiGetsTheReleaseExtension(t *testing.T) {
	piExtension := func(home string) string {
		return filepath.Join(home, ".pi", "agent", "extensions", "walkie.ts")
	}
	home := wiringtest.HarnessHome(t, ".agents")
	releaseWith(t, home, "1.0.0")
	if _, _, err := InstallIntegrations(home, []string{"pi"}); err != nil {
		t.Fatalf("pi install: %v", err)
	}
	// pi loads global extensions from ~/.pi/agent/extensions, so the release file goes there.
	if got := wiringtest.ReadTextOrEmpty(t, piExtension(home)); got != "export default function pi() {} // 1.0.0\n" {
		t.Fatalf("pi extension %q, want the release asset", got)
	}
	// omp has its own folder and gets nothing from a pi install.
	if _, err := os.Stat(filepath.Join(home, ".omp")); !os.IsNotExist(err) {
		t.Fatalf("a pi install made an omp folder: %v", err)
	}

	// omp and pi together: each keeps its own extension and they share the skill.
	both := wiringtest.HarnessHome(t, ".agents")
	wiringtest.WriteAsset(t, both, "1.0.0", "integrations/omp/walkie.ts", "omp extension\n")
	wiringtest.WriteAsset(t, both, "1.0.0", "integrations/pi/walkie.ts", "pi extension\n")
	if _, _, err := InstallIntegrations(both, []string{"omp", "pi"}); err != nil {
		t.Fatalf("omp and pi install: %v", err)
	}
	ompExtension := filepath.Join(both, ".omp", "agent", "extensions", "walkie.ts")
	if got := wiringtest.ReadTextOrEmpty(t, ompExtension); got != "omp extension\n" {
		t.Fatalf("omp extension %q, want its own asset", got)
	}
	if got := wiringtest.ReadTextOrEmpty(t, piExtension(both)); got != "pi extension\n" {
		t.Fatalf("pi extension %q, want its own asset", got)
	}

	// Dropping pi removes its extension only. The omp extension and the shared skill stay.
	_, removed, err := InstallIntegrations(both, []string{"omp"})
	if err != nil {
		t.Fatalf("switch to omp: %v", err)
	}
	if len(removed) != 1 || removed[0] != piExtension(both) {
		t.Fatalf("removed %v, want only the pi extension", removed)
	}
	if got := wiringtest.ReadTextOrEmpty(t, ompExtension); got != "omp extension\n" {
		t.Fatalf("the omp extension changed: %q", got)
	}
	if _, err := os.Stat(filepath.Join(both, ".agents", "skills", "walkie", "SKILL.md")); err != nil {
		t.Fatalf("omp lost the shared skill: %v", err)
	}
}

func TestInstallIntegrationsPiExtensionStandInWhenTheReleaseHasNone(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".agents")
	if _, _, err := InstallIntegrations(home, []string{"pi"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	got := wiringtest.ReadTextOrEmpty(t, filepath.Join(home, ".pi", "agent", "extensions", "walkie.ts"))
	// pi wants a default export that is a function, like omp, so the stand-in has an empty one.
	if got != "// walkie for pi: see integrations/pi/walkie.ts in the release\nexport default function () {}\n" {
		t.Fatalf("extension %q, want the stand-in", got)
	}
}

// wiredWithout writes a Claude Code settings file that runs every walkie hook except skip,
// the way the install wizard leaves it after a yes.
func wiredWithout(t *testing.T, home string, skip ...string) {
	t.Helper()
	var rows []Row
	for _, row := range Table {
		if row.Harness == "Claude Code" && !slices.Contains(skip, row.Hook) {
			rows = append(rows, row)
		}
	}
	if _, err := WriteHookWiring(home, filepath.Join(home, ".claude", "settings.json"), rows, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func writeTextFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

// backupCount is how many settings backups walkie made in the Claude Code folder.
func backupCount(t *testing.T, home string) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(home, ".claude", "settings.json.walkie-*.bak"))
	if err != nil {
		t.Fatal(err)
	}
	return len(matches)
}

// walkie update runs the refresh. Over an install from before the fork matcher it gives walkie's
// own SessionStart entry the new one; a matcher the user changed keeps every byte of the file.
func TestIntegrationRefreshGivesTheResumeHintTheForkMatcher(t *testing.T) {
	for _, c := range []struct{ name, matcher, want string }{
		{"the old matcher", "resume|clear", "resume|clear|fork"},
		{"a matcher of the user's own", "resume|clear|compact", "resume|clear|compact"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home, _, _, _, _ := installedThenUpdated(t)
			settings := filepath.Join(home, ".claude", "settings.json")
			wiredWithout(t, home)
			wired := wiringtest.ReadTextOrEmpty(t, settings)
			withMatcher := func(m string) string {
				return strings.Replace(wired, `"matcher": "resume|clear|fork"`, `"matcher": "`+m+`"`, 1)
			}
			writeTextFile(t, settings, withMatcher(c.matcher))
			warnings := RefreshIntegrations(home)
			if got := wiringtest.ReadTextOrEmpty(t, settings); got != withMatcher(c.want) {
				t.Fatalf("settings =\n%s\nwant\n%s", got, withMatcher(c.want))
			}
			changed := c.matcher != c.want
			if changed && (len(warnings) != 1 || !strings.Contains(warnings[0], settings) || !strings.Contains(warnings[0], "1 change") || backupCount(t, home) != 1) {
				t.Fatalf("warnings %v, %d backups; want one line naming the file with 1 change, and one backup", warnings, backupCount(t, home))
			}
			if !changed && (len(warnings) != 0 || backupCount(t, home) != 0) {
				t.Fatalf("warnings %v, %d backups; want none", warnings, backupCount(t, home))
			}
			// A second update has nothing left to do.
			if warnings := RefreshIntegrations(home); len(warnings) != 0 || wiringtest.ReadTextOrEmpty(t, settings) != withMatcher(c.want) {
				t.Fatalf("a second refresh said %v or changed the settings", warnings)
			}
		})
	}
}

func TestIntegrationRefreshWiresTheHooksItWrote(t *testing.T) {
	const skillSeenRel = ".claude/hooks/walkie-skill-seen.sh"
	const askGuardRel = ".claude/hooks/walkie-ask-guard.sh"
	cases := []struct {
		name string
		// setup shapes the settings file before the refresh runs.
		setup func(t *testing.T, home, settings string)
		// forget drops the skill-seen hook from the record and disk, like an install from
		// before that hook existed.
		forget bool
		wired  bool
		// line is a piece of the one line the refresh must print; empty means no line.
		line string
	}{
		{"settings that run walkie hooks get the new one", func(t *testing.T, home, _ string) {
			wiredWithout(t, home, skillSeenRel)
		}, true, true, "1 change"},
		{"settings with no walkie hook stay as they are", func(t *testing.T, _, settings string) {
			writeTextFile(t, settings, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"my-own.sh"}]}]}}`)
		}, true, false, "walkie install"},
		{"a missing settings file is not made", func(*testing.T, string, string) {}, true, false, "walkie install"},
		{"settings that do not parse stay as they are", func(t *testing.T, _, settings string) {
			writeTextFile(t, settings, `{"hooks": `)
		}, true, false, "walkie install"},
		{"a linked settings file stays as it is", func(t *testing.T, home, settings string) {
			wiredWithout(t, home, skillSeenRel)
			real := filepath.Join(home, "real-settings.json")
			if err := os.Rename(settings, real); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, settings); err != nil {
				t.Fatal(err)
			}
		}, true, false, "symlink"},
		{"an entry the user took out stays out", func(t *testing.T, home, _ string) {
			wiredWithout(t, home, askGuardRel)
		}, false, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home, _, _, _, _ := installedThenUpdated(t)
			settings := filepath.Join(home, ".claude", "settings.json")
			if tc.forget {
				forgetIntegration(t, home, filepath.Join(home, skillSeenRel))
			}
			tc.setup(t, home, settings)
			before := wiringtest.ReadTextOrEmpty(t, settings)
			backups := backupCount(t, home)
			warnings := RefreshIntegrations(home)
			if tc.line == "" && len(warnings) != 0 {
				t.Fatalf("warnings %v, want none", warnings)
			}
			if tc.line != "" && (len(warnings) != 1 || !strings.Contains(warnings[0], settings) || !strings.Contains(warnings[0], tc.line)) {
				t.Fatalf("warnings %v, want one line naming %s with %q", warnings, settings, tc.line)
			}
			byEvent, _ := readHookCommands(home, settings)
			runs := slices.Contains(byEvent["PreToolUse"], filepath.Join(home, skillSeenRel))
			if !tc.wired {
				if got := wiringtest.ReadTextOrEmpty(t, settings); got != before {
					t.Fatalf("settings changed to %q, want them as they were", got)
				}
				if runs && tc.forget {
					t.Fatal("the new hook was wired without a yes")
				}
				if !tc.forget && slices.Contains(byEvent["PreToolUse"], filepath.Join(home, askGuardRel)) {
					t.Fatal("an entry the user took out came back")
				}
				if _, err := os.Lstat(settings); tc.name == "a missing settings file is not made" && !os.IsNotExist(err) {
					t.Fatalf("the refresh made a settings file: %v", err)
				}
				return
			}
			if !runs || !strings.Contains(wiringtest.ReadTextOrEmpty(t, settings), `"matcher": "Skill"`) {
				t.Fatalf("settings do not run the new hook under PreToolUse with matcher Skill:\n%s", wiringtest.ReadTextOrEmpty(t, settings))
			}
			if got := backupCount(t, home); got != backups+1 || !strings.Contains(warnings[0], "backup") {
				t.Fatalf("backups %d -> %d, line %q; want one new backup named", backups, got, warnings[0])
			}
			// A second refresh has nothing left to do.
			after := wiringtest.ReadTextOrEmpty(t, settings)
			if warnings := RefreshIntegrations(home); len(warnings) != 0 {
				t.Fatalf("second refresh warnings %v, want none", warnings)
			}
			if wiringtest.ReadTextOrEmpty(t, settings) != after || backupCount(t, home) != backups+1 {
				t.Fatal("a second refresh changed the settings or made a backup")
			}
		})
	}
}
