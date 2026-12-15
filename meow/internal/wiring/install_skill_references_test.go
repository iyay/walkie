package wiring

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/releases"
	"walkie/internal/wiring/wiringtest"
)

func TestSkillReferenceInstall(t *testing.T) {
	for _, harness := range []string{"Claude Code", "Codex", "omp", "pi", "OpenCode"} {
		t.Run(harness, func(t *testing.T) {
			home := wiringtest.HarnessHome(t, ".claude", ".codex", ".agents", ".config/opencode")
			wiringtest.WriteAsset(t, home, "1.0.0", "SKILL.md", "Read [watching](references/watch.md).\n")
			wiringtest.WriteAsset(t, home, "1.0.0", "references/watch.md", "Wait for an order.\n")
			if _, _, err := InstallIntegrations(home, []string{harness}); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(home, ".agents/skills/walkie")
			if harness == "Claude Code" {
				root = filepath.Join(home, ".claude/skills/walkie")
			}
			for rel, want := range map[string]string{"SKILL.md": "Read [watching](references/watch.md).\n", "references/watch.md": "Wait for an order.\n"} {
				if got, err := os.ReadFile(filepath.Join(root, rel)); err != nil || string(got) != want {
					t.Fatalf("%s: %q, %v", rel, got, err)
				}
			}
		})
	}
}

func TestSkillReferenceInstallRefreshPreservesCore(t *testing.T) {
	for _, failure := range []string{"unowned", "edited", "missing", "write"} {
		t.Run(failure, func(t *testing.T) {
			home := wiringtest.HarnessHome(t, ".claude")
			for _, version := range []string{"1.0.0", "2.0.0"} {
				releaseWith(t, home, version)
			}
			old := "Old instructions.\n"
			if failure == "edited" {
				old = "Old [watch](references/watch.md).\n"
				wiringtest.WriteAsset(t, home, "1.0.0", "references/watch.md", "Old watch.\n")
			}
			wiringtest.WriteAsset(t, home, "1.0.0", "SKILL.md", old)
			if err := releases.WriteUpdateState(home, releases.UpdateState{Current: "1.0.0"}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := InstallIntegrations(home, []string{"Claude Code"}); err != nil {
				t.Fatal(err)
			}
			ref := filepath.Join(home, ".claude/skills/walkie/references/watch.md")
			if failure == "unowned" || failure == "edited" {
				if err := os.MkdirAll(filepath.Dir(ref), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(ref, []byte("Custom watch.\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			wiringtest.WriteAsset(t, home, "2.0.0", "SKILL.md", "New [watch](references/watch.md).\n")
			if failure != "missing" {
				wiringtest.WriteAsset(t, home, "2.0.0", "references/watch.md", "New watch.\n")
			}
			if err := releases.WriteUpdateState(home, releases.UpdateState{Current: "2.0.0"}); err != nil {
				t.Fatal(err)
			}
			if failure == "write" {
				before := RenameFile
				RenameFile = func(from, to string) error {
					if to == ref {
						return errors.New("reference write refused")
					}
					return before(from, to)
				}
				t.Cleanup(func() { RenameFile = before })
			}
			if warnings := RefreshIntegrations(home); len(warnings) == 0 {
				t.Fatal("missing conflict warning")
			}
			if data, err := os.ReadFile(filepath.Join(home, ".claude/skills/walkie/SKILL.md")); err != nil || string(data) != old {
				t.Fatalf("old core changed: %q, %v", data, err)
			}
			if failure == "unowned" || failure == "edited" {
				if data, _ := os.ReadFile(ref); string(data) != "Custom watch.\n" {
					t.Fatalf("custom reference changed: %q", data)
				}
			}
		})
	}
}

func TestSkillReferenceInstallRejectsSourceSymlink(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".claude")
	wiringtest.WriteAsset(t, home, "1.0.0", "SKILL.md", "Read [watch](references/watch.md).\n")
	wiringtest.WriteAsset(t, home, "1.0.0", "references/other.md", "Other.\n")
	dir := filepath.Join(releases.AppVersionsDir(home), "1.0.0", "references")
	if err := os.Symlink("other.md", filepath.Join(dir, "watch.md")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code"}); err == nil {
		t.Fatal("accepted a symlink reference")
	}
}

func TestSkillReferenceInstallNamedSkillFailure(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".claude")
	wiringtest.WriteAsset(t, home, "1.0.0", "SKILL.md", "Read [watch](references/SKILL.md).\n")
	wiringtest.WriteAsset(t, home, "1.0.0", "references/SKILL.md", "Wait.\n")
	before := RenameFile
	RenameFile = func(from, to string) error {
		if strings.Contains(to, "/references/") {
			return errors.New("reference refused")
		}
		return before(from, to)
	}
	t.Cleanup(func() { RenameFile = before })
	if _, _, err := InstallIntegrations(home, []string{"Claude Code"}); err == nil {
		t.Fatal("no write failure")
	}
	if _, err := os.Stat(filepath.Join(home, ".claude/skills/walkie/SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("core published before reference: %v", err)
	}
}

func TestSkillReferenceInstallRefreshKeepsOldLinksOnWriteFailure(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".claude")
	for _, v := range []string{"1.0.0", "2.0.0"} {
		releaseWith(t, home, v)
	}
	wiringtest.WriteAsset(t, home, "1.0.0", "SKILL.md", "Read [watch](references/watch.md).\n")
	wiringtest.WriteAsset(t, home, "1.0.0", "references/watch.md", "Old watch.\n")
	if err := releases.WriteUpdateState(home, releases.UpdateState{Current: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"Claude Code"}); err != nil {
		t.Fatal(err)
	}
	wiringtest.WriteAsset(t, home, "2.0.0", "SKILL.md", "New [watch](references/watch.md).\n")
	wiringtest.WriteAsset(t, home, "2.0.0", "references/watch.md", "Read [extra](z-extra.md).\n")
	wiringtest.WriteAsset(t, home, "2.0.0", "references/z-extra.md", "Extra.\n")
	if err := releases.WriteUpdateState(home, releases.UpdateState{Current: "2.0.0"}); err != nil {
		t.Fatal(err)
	}
	before := RenameFile
	RenameFile = func(from, to string) error {
		if filepath.Base(to) == "z-extra.md" {
			return errors.New("new reference refused")
		}
		return before(from, to)
	}
	t.Cleanup(func() { RenameFile = before })
	if warnings := RefreshIntegrations(home); len(warnings) == 0 {
		t.Fatal("no warning")
	}
	ref := filepath.Join(home, ".claude/skills/walkie/references/watch.md")
	if data, _ := os.ReadFile(ref); string(data) != "Old watch.\n" {
		t.Fatalf("old core now points to an incomplete reference: %q", data)
	}
}

func TestSkillReferenceInstallRefreshAndRollback(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".codex", ".agents")
	for _, v := range []string{"1.0.0", "2.0.0"} {
		for _, rel := range []string{"integrations/codex/walkie-ask-guard.sh", "integrations/codex/walkie-harness-event.sh", "integrations/codex/walkie-permission-guard.sh", "integrations/omp/walkie.ts"} {
			wiringtest.WriteAsset(t, home, v, rel, "fixture\n")
		}
	}
	wiringtest.WriteAsset(t, home, "1.0.0", "SKILL.md", "Old self-contained instructions.\n")
	if err := releases.WriteUpdateState(home, releases.UpdateState{Current: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallIntegrations(home, []string{"Codex", "omp"}); err != nil {
		t.Fatal(err)
	}
	wiringtest.WriteAsset(t, home, "2.0.0", "SKILL.md", "Read [watch](references/watch.md).\n")
	wiringtest.WriteAsset(t, home, "2.0.0", "references/watch.md", "Wait.\n")
	if err := releases.WriteUpdateState(home, releases.UpdateState{Current: "2.0.0"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if warnings := RefreshIntegrations(home); len(warnings) != 0 {
			t.Fatal(warnings)
		}
		if data, err := os.ReadFile(filepath.Join(home, ".agents/skills/walkie/references/watch.md")); err != nil || string(data) != "Wait.\n" {
			t.Fatalf("reference: %q, %v", data, err)
		}
	}
	if _, _, err := InstallIntegrations(home, []string{"omp"}); err != nil {
		t.Fatal(err)
	}
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		t.Fatal(err)
	}
	ref := filepath.Join(home, ".agents/skills/walkie/references/watch.md")
	if got := strings.Join(manifest.Files[ref].Harnesses, ","); got != "omp" {
		t.Fatalf("owners %q", got)
	}
	if err := releases.WriteUpdateState(home, releases.UpdateState{Current: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if warnings := RefreshIntegrations(home); len(warnings) != 0 {
		t.Fatal(warnings)
	}
	if data, err := os.ReadFile(filepath.Join(home, ".agents/skills/walkie/SKILL.md")); err != nil || string(data) != "Old self-contained instructions.\n" {
		t.Fatalf("rollback: %q, %v", data, err)
	}
}

func TestSkillReferenceInstallRejectsLinkedDestination(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".claude/skills/walkie")
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(home, ".claude/skills/walkie/references")); err != nil {
		t.Fatal(err)
	}
	wiringtest.WriteAsset(t, home, "1.0.0", "SKILL.md", "Read [watch](references/watch.md).\n")
	wiringtest.WriteAsset(t, home, "1.0.0", "references/watch.md", "Wait.\n")
	if _, _, err := InstallIntegrations(home, []string{"Claude Code"}); err == nil {
		t.Fatal("installed through a symlink")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("outside directory changed: %v, %v", entries, err)
	}
}

func TestSkillReferenceInstallMissingOrUnsafe(t *testing.T) {
	for _, link := range []string{"references/missing.md", "../outside.md", "references/../../outside.md", "/outside.md"} {
		t.Run(link, func(t *testing.T) {
			home := wiringtest.HarnessHome(t, ".claude")
			wiringtest.WriteAsset(t, home, "1.0.0", "SKILL.md", "Read [instructions]("+link+").\n")
			if _, _, err := InstallIntegrations(home, []string{"Claude Code"}); err == nil {
				t.Fatal("installed a core with a missing or unsafe reference")
			}
			if _, err := os.Stat(filepath.Join(home, ".claude/skills/walkie/SKILL.md")); !os.IsNotExist(err) {
				t.Fatalf("unusable core was installed: %v", err)
			}
		})
	}
}
