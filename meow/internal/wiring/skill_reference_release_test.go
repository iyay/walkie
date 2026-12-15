package wiring

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/wiring/wiringtest"
)

func TestSkillReferenceRelease(t *testing.T) {
	for _, mode := range []string{"complete", "missing", "monolithic"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			put := func(rel, body string, perm os.FileMode) {
				t.Helper()
				file := filepath.Join(root, rel)
				if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(body), perm); err != nil {
					t.Fatal(err)
				}
			}
			script, err := os.ReadFile("../../../release/build.sh")
			if err != nil {
				t.Fatal(err)
			}
			put("release/build.sh", string(script), 0700)
			put("release/README.md", "Release instructions.\n", 0600)
			put(".acta/private.md", "Never ship this.\n", 0600)
			core := "Read [watch](references/watch.md).\n"
			if mode == "monolithic" {
				core = "Self-contained instructions.\n"
			}
			put("SKILL.md", core, 0600)
			if mode == "complete" {
				put("references/watch.md", "Wait.\n", 0600)
			}
			for _, harness := range []string{"opencode", "claude", "codex", "omp", "pi"} {
				put("integrations/"+harness+"/fixture", "integration\n", 0600)
			}
			if err := os.MkdirAll(filepath.Join(root, "meow"), 0700); err != nil {
				t.Fatal(err)
			}
			// Only the compiler is fake; the real script copies and archives the fixture.
			put("bin/go", "#!/bin/sh\nwhile [ $# -gt 0 ]; do\n if [ \"$1\" = -o ]; then shift; printf fake > \"$1\"; exit 0; fi\n shift\ndone\nexit 1\n", 0700)
			cmd := exec.Command("sh", filepath.Join(root, "release/build.sh"))
			cmd.Env = append(os.Environ(), "VERSION=1.2.3", "TARGET=linux/arm64", "SKIP_HELPERS=1", "OUT="+filepath.Join(root, "out"), "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("package: %v\n%s", err, out)
			}
			archive, err := os.Open(filepath.Join(root, "out/walkie_1.2.3_linux_arm64.tar.gz"))
			if err != nil {
				t.Fatal(err)
			}
			defer archive.Close()
			gz, err := gzip.NewReader(archive)
			if err != nil {
				t.Fatal(err)
			}
			defer gz.Close()
			home := wiringtest.HarnessHome(t, ".codex")
			tr := tar.NewReader(gz)
			files := map[string]string{}
			for {
				header, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if header.Typeflag != tar.TypeReg {
					continue
				}
				name := strings.TrimPrefix(header.Name, "./")
				if strings.Contains(name, ".acta") {
					t.Fatalf("private asset shipped: %s", name)
				}
				data, err := io.ReadAll(tr)
				if err != nil {
					t.Fatal(err)
				}
				files[name] = string(data)
				wiringtest.WriteAsset(t, home, "1.2.3", name, string(data))
			}
			if files["SKILL.md"] != core {
				t.Fatal("core absent from archive")
			}
			if mode == "complete" && files["references/watch.md"] != "Wait.\n" {
				t.Fatal("linked reference absent from archive")
			}
			_, _, err = InstallIntegrations(home, []string{"Codex"})
			if mode == "missing" {
				if err == nil {
					t.Fatal("incomplete archive installed")
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}
