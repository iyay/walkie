package wiring

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/wiring/wiringtest"
)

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
	m := IntegrationManifest{Files: map[string]IntegrationEntry{
		old: {Harnesses: []string{"Codex"}, Digest: DigestOf("old skill\n")},
	}}
	if shared {
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, []byte("old shared skill\n"), 0600); err != nil {
			t.Fatal(err)
		}
		m.Files[dest] = IntegrationEntry{Harnesses: []string{"omp"}, Digest: DigestOf("old shared skill\n")}
	}
	if err := SaveIntegrationManifest(home, m); err != nil {
		t.Fatal(err)
	}
	return home, old, dest
}

func TestSharedSkillMigrationRecovery(t *testing.T) {
	for _, failure := range []string{"destination write", "manifest write", "after rename", "legacy removal", "after removal", "missing release"} {
		t.Run(failure, func(t *testing.T) {
			home, old, dest := legacySkillHome(t, false)
			savedRename := RenameFile
			t.Cleanup(func() { RenameFile = savedRename; os.Chmod(filepath.Dir(old), 0700) })
			unblock := func() {}
			switch failure {
			case "destination write":
				RenameFile = func(string, string) error { return errors.New("write refused") }
			case "manifest write":
				unblock = wiringtest.BlockRecordSave(t, ManifestPath(home))
			case "after rename":
				RenameFile = func(from, to string) error {
					if err := savedRename(from, to); err != nil {
						return err
					}
					panic("interrupted after rename")
				}
			case "legacy removal":
				RenameFile = func(from, to string) error {
					if err := savedRename(from, to); err != nil {
						return err
					}
					return os.Chmod(filepath.Dir(old), 0500)
				}
			case "after removal":
				if err := os.Remove(old); err != nil {
					t.Fatal(err)
				}
			case "missing release":
				if err := os.Remove(filepath.Join(home, ".local/share/walkie/versions/2.0.0/SKILL.md")); err != nil {
					t.Fatal(err)
				}
			}
			if failure != "after removal" {
				func() {
					defer func() {
						if r := recover(); r != nil && failure != "after rename" {
							panic(r)
						}
					}()
					warnings := RefreshIntegrations(home)
					if len(warnings) == 0 {
						t.Fatal("interrupted migration reported success")
					}
				}()
				if got := wiringtest.ReadTextOrEmpty(t, old); got != "old skill\n" {
					t.Fatalf("last usable legacy skill lost: %q", got)
				}
				m, err := ReadIntegrationManifest(home)
				if err != nil {
					t.Fatal(err)
				}
				if _, known := m.Files[old]; !known {
					t.Fatal("retry ownership discarded")
				}
				if failure == "legacy removal" {
					if got := wiringtest.ReadTextOrEmpty(t, dest); got != "released skill\n" || m.Files[dest].Digest != DigestOf(got) {
						t.Fatal("legacy removal was attempted before the shared skill was recorded")
					}
				}
			}
			RenameFile = savedRename
			unblock()
			if err := os.Chmod(filepath.Dir(old), 0700); err != nil {
				t.Fatal(err)
			}
			if failure == "missing release" {
				if err := os.WriteFile(filepath.Join(home, ".local/share/walkie/versions/2.0.0/SKILL.md"), []byte("released skill\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if warnings := RefreshIntegrations(home); len(warnings) != 0 {
				t.Fatalf("retry failed: %v", warnings)
			}
			if _, err := os.Stat(old); !os.IsNotExist(err) {
				t.Fatalf("legacy skill remains after retry: %v", err)
			}
			if got := wiringtest.ReadTextOrEmpty(t, dest); got != "released skill\n" {
				t.Fatalf("retry lost shared skill: %q", got)
			}
		})
	}
}

func TestSharedSkillMigrationRechecksBeforeRemoval(t *testing.T) {
	for _, edited := range []string{"source", "target"} {
		t.Run(edited, func(t *testing.T) {
			home, old, dest := legacySkillHome(t, false)
			saved := RenameFile
			t.Cleanup(func() { RenameFile = saved })
			RenameFile = func(from, to string) error {
				if err := saved(from, to); err != nil {
					return err
				}
				path := old
				if edited == "target" {
					path = dest
				}
				return os.WriteFile(path, []byte("edited during migration\n"), 0600)
			}
			if warnings := RefreshIntegrations(home); len(warnings) == 0 {
				t.Fatal("concurrent edit reported migration success")
			}
			want := "old skill\n"
			if edited == "source" {
				want = "edited during migration\n"
			}
			if got := wiringtest.ReadTextOrEmpty(t, old); got != want {
				t.Fatalf("legacy skill removed despite edit: %q", got)
			}
		})
	}
}

func TestSharedSkillMigrationRecoversLegacyPendingWrite(t *testing.T) {
	for _, recorded := range []bool{false, true} {
		name := "first install"
		if recorded {
			name = "upgrade"
		}
		t.Run(name, func(t *testing.T) {
			home, old, dest := legacySkillHome(t, false)
			if !recorded {
				if err := SaveIntegrationManifest(home, IntegrationManifest{Files: map[string]IntegrationEntry{}}); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(old, []byte("interrupted legacy write\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := WritePending(home, PendingWrite{Path: old, Harnesses: []string{"Codex"}, Digest: DigestOf("interrupted legacy write\n")}); err != nil {
				t.Fatal(err)
			}
			if warnings := RefreshIntegrations(home); len(warnings) != 0 {
				t.Fatalf("valid legacy journal was not recovered: %v", warnings)
			}
			if got := wiringtest.ReadTextOrEmpty(t, dest); got != "released skill\n" {
				t.Fatalf("legacy journal did not enable migration: %q", got)
			}
			if _, err := os.Stat(old); !os.IsNotExist(err) {
				t.Fatalf("legacy skill still exists: %v", err)
			}
		})
	}
}

func TestSharedSkillMigrationRejectsUnsafeLegacyJournal(t *testing.T) {
	for _, kind := range []string{"wrong digest", "wrong owner", "file link", "parent link"} {
		t.Run(kind, func(t *testing.T) {
			home, old, _ := legacySkillHome(t, false)
			if err := os.WriteFile(old, []byte("interrupted legacy write\n"), 0600); err != nil {
				t.Fatal(err)
			}
			p := PendingWrite{Path: old, Harnesses: []string{"Codex"}, Digest: DigestOf("interrupted legacy write\n")}
			switch kind {
			case "wrong digest":
				p.Digest = "not the file's digest"
			case "wrong owner":
				p.Harnesses = []string{"OpenCode"}
			case "file link":
				if err := os.Rename(old, old+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(old+".original", old); err != nil {
					t.Fatal(err)
				}
			case "parent link":
				dir := filepath.Dir(old)
				if err := os.Rename(dir, dir+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(dir+".original", dir); err != nil {
					t.Fatal(err)
				}
			}
			if err := WritePending(home, p); err != nil {
				t.Fatal(err)
			}
			SettlePending(home)
			m, err := ReadIntegrationManifest(home)
			if err != nil {
				t.Fatal(err)
			}
			if m.Files[old].Digest != DigestOf("old skill\n") {
				t.Fatal("unsafe journal adopted a new digest")
			}
		})
	}
}

func TestSharedSkillMigration(t *testing.T) {
	for _, refresh := range []bool{false, true} {
		for _, shared := range []bool{false, true} {
			name := "install"
			if refresh {
				name = "refresh"
			}
			if shared {
				name += "+shared"
			}
			t.Run(name, func(t *testing.T) {
				home, old, dest := legacySkillHome(t, shared)
				for repeat := 0; repeat < 2; repeat++ {
					if refresh {
						if warnings := RefreshIntegrations(home); len(warnings) != 0 {
							t.Fatalf("refresh: %v", warnings)
						}
					} else if _, _, err := InstallIntegrations(home, []string{"Codex", "pi"}); err != nil {
						t.Fatal(err)
					}
					if _, err := os.Lstat(old); !os.IsNotExist(err) {
						t.Fatalf("duplicate remains: %v", err)
					}
					if got := wiringtest.ReadTextOrEmpty(t, dest); got != "released skill\n" {
						t.Fatalf("shared skill = %q", got)
					}
					m, err := ReadIntegrationManifest(home)
					if err != nil {
						t.Fatal(err)
					}
					if _, exists := m.Files[old]; exists {
						t.Fatal("legacy ownership remains after removal")
					}
					wantOwners := "Codex,pi"
					if refresh {
						wantOwners = "Codex"
						if shared {
							wantOwners = "Codex,omp"
						}
					}
					if got := strings.Join(m.Files[dest].Harnesses, ","); got != wantOwners {
						t.Fatalf("owners = %q, want %q", got, wantOwners)
					}
					if m.Files[dest].Digest != DigestOf("released skill\n") {
						t.Fatal("shared bytes are not recorded")
					}
				}
				if got := wiringtest.ReadTextOrEmpty(t, filepath.Join(filepath.Dir(old), "notes.txt")); got != "keep me\n" {
					t.Fatalf("unrelated file changed: %q", got)
				}
				if _, err := os.Stat(filepath.Join(home, ".config/opencode/plugins/walkie.ts")); !os.IsNotExist(err) {
					t.Fatalf("unrelated integration created: %v", err)
				}
			})
		}
	}
}

func TestSharedSkillMigrationPreservesUnsafeFiles(t *testing.T) {
	for _, kind := range []string{"edited source", "unmanaged source", "unreadable source", "source link", "source parent link", "edited target", "unmanaged target", "target link", "target directory", "unexpected owner"} {
		for _, refresh := range []bool{false, true} {
			name := kind + "/install"
			if refresh {
				name = kind + "/refresh"
			}
			t.Run(name, func(t *testing.T) {
				home, old, dest := legacySkillHome(t, true)
				m, err := ReadIntegrationManifest(home)
				if err != nil {
					t.Fatal(err)
				}
				sourceBefore, targetBefore := "old skill\n", "old shared skill\n"
				must := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				switch kind {
				case "edited source":
					sourceBefore = "my source\n"
					must(os.WriteFile(old, []byte(sourceBefore), 0600))
				case "unmanaged source":
					delete(m.Files, old)
				case "unreadable source":
					must(os.Chmod(old, 0000))
					t.Cleanup(func() { os.Chmod(old, 0600) })
				case "source link":
					must(os.Rename(old, old+".original"))
					must(os.Symlink(old+".original", old))
				case "source parent link":
					dir := filepath.Dir(old)
					must(os.Rename(dir, dir+".original"))
					must(os.Symlink(dir+".original", dir))
				case "edited target":
					targetBefore = "my target\n"
					must(os.WriteFile(dest, []byte(targetBefore), 0600))
				case "unmanaged target":
					delete(m.Files, dest)
				case "target link":
					must(os.Rename(dest, dest+".original"))
					must(os.Symlink(dest+".original", dest))
				case "target directory":
					must(os.Remove(dest))
					must(os.Mkdir(dest, 0700))
				case "unexpected owner":
					e := m.Files[old]
					e.Harnesses = []string{"OpenCode"}
					m.Files[old] = e
				}
				must(SaveIntegrationManifest(home, m))
				if refresh {
					if warnings := RefreshIntegrations(home); len(warnings) == 0 {
						t.Fatal("unsafe migration reported no warning")
					}
				} else if _, _, err := InstallIntegrations(home, []string{"Codex", "omp"}); err == nil {
					t.Fatal("unsafe migration reported success")
				}
				if kind != "unreadable source" {
					if got := wiringtest.ReadTextOrEmpty(t, old); got != sourceBefore {
						t.Fatalf("source changed: %q", got)
					}
				}
				if kind != "target directory" {
					if got := wiringtest.ReadTextOrEmpty(t, dest); got != targetBefore {
						t.Fatalf("target changed: %q", got)
					}
				}
			})
		}
	}
}

func TestSkillReferenceInstallLegacyMigrationFailure(t *testing.T) {
	for _, failure := range []string{"write", "unowned"} {
		t.Run(failure, func(t *testing.T) {
			home, old, dest := legacySkillHome(t, false)
			wiringtest.WriteAsset(t, home, "2.0.0", "SKILL.md", "Read [watch](references/watch.md).\n")
			wiringtest.WriteAsset(t, home, "2.0.0", "references/watch.md", "Wait.\n")
			ref := filepath.Join(filepath.Dir(dest), "references/watch.md")
			if failure == "write" {
				before := RenameFile
				RenameFile = func(from, to string) error {
					if to == ref {
						return errors.New("reference refused")
					}
					return before(from, to)
				}
				t.Cleanup(func() { RenameFile = before })
			} else {
				if err := os.MkdirAll(filepath.Dir(ref), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(ref, []byte("Custom.\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := InstallIntegrations(home, []string{"Codex"}); err == nil {
				t.Fatal("migration did not refuse")
			}
			if data, _ := os.ReadFile(old); string(data) != "old skill\n" {
				t.Fatalf("usable legacy core lost: %q", data)
			}
			if _, err := os.Stat(dest); !os.IsNotExist(err) {
				t.Fatalf("new core published: %v", err)
			}
		})
	}
}
