package app

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The fake curl serves files from CURL_DIR by their last path part, answers -w with the
// address in CURL_REDIRECT, fails like curl -f for anything missing, and logs every call.
const fakeCurl = `#!/bin/sh
printf '%s\n' "$*" >> "$CURL_LOG"
out=
fmt=
while [ $# -gt 1 ]; do
  case $1 in
    -o) out=$2; shift ;;
    -w) fmt=$2; shift ;;
  esac
  shift
done
url=$1
case $fmt in
  *url_effective*)
    [ -n "$CURL_REDIRECT" ] || exit 22
    printf '%s' "$CURL_REDIRECT"
    exit 0 ;;
esac
file=$CURL_DIR/${url##*/}
[ -f "$file" ] || exit 22
if [ -n "$out" ]; then cp "$file" "$out"; else cat "$file"; fi
`

// scriptRun is one run of site/install.sh on a made-up machine.
type scriptRun struct {
	system, machine string
	home            string
	tty             string // a file the wizard reads; empty means a path that does not exist
	redirect        string
	curlDir         string
	pipe            bool     // run it as cat install.sh | sh
	tools           []string // when set, PATH holds only the fakes and these commands
	env             []string
}

type scriptResult struct {
	said     string
	err      error
	curlLog  string
	walkie   string // what the fake walkie recorded
	exitCode int
}

// runInstallScript runs the real script with a fake uname and curl first on PATH.
func runInstallScript(t *testing.T, r scriptRun) scriptResult {
	t.Helper()
	stub := t.TempDir()
	uname := "#!/bin/sh\ncase \"$1\" in -s) echo " + r.system + ";; -m) echo " + r.machine + ";; *) echo " + r.system + ";; esac\n"
	for name, body := range map[string]string{"uname": uname, "curl": fakeCurl} {
		if err := os.WriteFile(filepath.Join(stub, name), []byte(body), 0755); err != nil {
			t.Fatal(err)
		}
	}
	work := t.TempDir()
	curlLog := filepath.Join(work, "curl.log")
	walkieLog := filepath.Join(work, "ran.log")
	if r.curlDir == "" {
		r.curlDir = t.TempDir()
	}
	if r.tty == "" {
		r.tty = filepath.Join(work, "no-such-tty")
	}
	script, err := filepath.Abs(filepath.Join("../../..", "site", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	path := stub + ":" + os.Getenv("PATH")
	if len(r.tools) > 0 {
		for _, name := range r.tools {
			found, err := exec.LookPath(name)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(found, filepath.Join(stub, name)); err != nil {
				t.Fatal(err)
			}
		}
		path = stub
	}
	cmd := exec.Command("sh", script)
	if r.pipe {
		body, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		cmd = exec.Command("sh")
		cmd.Stdin = strings.NewReader(string(body))
	}
	cmd.Env = append(append(os.Environ(),
		"HOME="+r.home, "PATH="+path, "TMPDIR="+work,
		"CURL_LOG="+curlLog, "CURL_DIR="+r.curlDir, "CURL_REDIRECT="+r.redirect,
		"WALKIE_FAKE_LOG="+walkieLog, "WALKIE_INSTALL_TTY="+r.tty), r.env...)
	got, runErr := cmd.CombinedOutput()
	res := scriptResult{said: string(got), err: runErr}
	if ee, ok := runErr.(*exec.ExitError); ok {
		res.exitCode = ee.ExitCode()
	}
	if b, err := os.ReadFile(curlLog); err == nil {
		res.curlLog = string(b)
	}
	if b, err := os.ReadFile(walkieLog); err == nil {
		res.walkie = string(b)
	}
	return res
}

// homeFiles lists every path under home with its size, so a test can see nothing changed.
func homeFiles(t *testing.T, home string) map[string]int64 {
	t.Helper()
	files := map[string]int64{}
	err := filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files[p] = info.Size()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// putInstalledWalkie gives home what the installed check looks for.
func putInstalledWalkie(t *testing.T, home string) {
	t.Helper()
	bin := filepath.Join(home, ".local", "bin")
	state := filepath.Join(home, ".local", "share", "walkie")
	for _, d := range []string{bin, state} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "walkie"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "state.json"), []byte("{}\n"), 0644); err != nil {
		t.Fatal(err)
	}
}

// A machine the script cannot serve, or one that already has walkie, gets a plain message
// and nothing else: no download, no change in the home folder.
func TestInstallScriptStopsBeforeAnyDownload(t *testing.T) {
	tty := filepath.Join(t.TempDir(), "tty")
	if err := os.WriteFile(tty, []byte("\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name            string
		system, machine string
		installed       bool
		tty             string
		code            int
		say             string
	}{
		{"unknown system", "FreeBSD", "x86_64", false, tty, 1, "FreeBSD) is not supported"},
		{"unknown processor", "Linux", "riscv64", false, tty, 1, "riscv64) is not supported"},
		{"Intel Mac", "Darwin", "x86_64", false, tty, 1, "does not run on Intel Macs"},
		{"walkie installed", "Linux", "x86_64", true, tty, 0, "walkie update"},
		{"no terminal", "Linux", "x86_64", false, "", 1, "in a terminal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if tc.installed {
				putInstalledWalkie(t, home)
			}
			before := homeFiles(t, home)
			res := runInstallScript(t, scriptRun{system: tc.system, machine: tc.machine, home: home, tty: tc.tty})
			if res.exitCode != tc.code {
				t.Fatalf("exit %d, want %d\n%s", res.exitCode, tc.code, res.said)
			}
			if !strings.Contains(res.said, tc.say) {
				t.Fatalf("said %q, want it to hold %q", res.said, tc.say)
			}
			if res.curlLog != "" {
				t.Fatalf("curl was called: %q", res.curlLog)
			}
			if after := homeFiles(t, home); !reflect.DeepEqual(before, after) {
				t.Fatalf("home changed: before %v, after %v", before, after)
			}
		})
	}
}

// stdinReadingWalkie is a fake walkie that also records the first line it reads from its
// input, so a test can see the wizard got its answers from the tty file.
const stdinReadingWalkie = "#!/bin/sh\nread line\necho \"ran $WALKIE_TARGET $* got $line\" >> \"$WALKIE_FAKE_LOG\"\n"

// putRelease writes the files a Release holds for one target into dir: the archive, whose
// walkie reads one line of input, and its .sha256.
func putRelease(t *testing.T, dir, version, target string) string {
	t.Helper()
	os_, arch, _ := strings.Cut(target, "/")
	name := fmt.Sprintf("walkie_%s_%s_%s.tar.gz", version, os_, arch)
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "./walkie", Mode: 0755, Size: int64(len(stdinReadingWalkie)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	tw.Write([]byte(stdinReadingWalkie))
	tw.Close()
	gz.Close()
	f.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if err := os.WriteFile(path+".sha256", []byte(hex.EncodeToString(sum[:])+"  "+name+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return name
}

// A machine with no walkie gets the newest stable release for its own target, checked
// against its sum, and the wizard reads its answers from the tty file whether the script
// is run as a file or piped into sh.
func TestInstallScriptInstallsTheCheckedNewestRelease(t *testing.T) {
	for _, mode := range []struct {
		name string
		pipe bool
	}{{"as a file", false}, {"through a pipe", true}} {
		t.Run(mode.name, func(t *testing.T) {
			rel := t.TempDir()
			putRelease(t, rel, "1.2.3", "linux/arm64")
			putRelease(t, rel, "1.2.3", "linux/amd64")
			tty := filepath.Join(t.TempDir(), "tty")
			if err := os.WriteFile(tty, []byte("yes please\n"), 0644); err != nil {
				t.Fatal(err)
			}
			res := runInstallScript(t, scriptRun{
				system: "Linux", machine: "aarch64", home: t.TempDir(), tty: tty, curlDir: rel, pipe: mode.pipe,
				redirect: "https://github.com/iyay/walkie/releases/tag/v1.2.3",
				env:      []string{"WALKIE_TARGET=linux/arm64"},
			})
			if res.err != nil {
				t.Fatalf("script: %v\n%s", res.err, res.said)
			}
			want := "ran linux/arm64 install --bundle "
			if !strings.HasPrefix(res.walkie, want) || !strings.HasSuffix(strings.TrimSpace(res.walkie), "walkie_1.2.3_linux_arm64.tar.gz got yes please") || strings.Count(res.walkie, "ran ") != 1 {
				t.Fatalf("walkie ran %q, want one install of the linux/arm64 archive with the tty line", res.walkie)
			}
			calls := strings.Split(strings.TrimSpace(res.curlLog), "\n")
			if len(calls) != 3 {
				t.Fatalf("curl calls %q, want the lookup and two downloads", calls)
			}
			for _, c := range calls {
				if !strings.Contains(c, "--proto =https") || !strings.Contains(c, "--proto-redir =https") || !strings.Contains(c, "-f") || !strings.Contains(c, "https://github.com/iyay/walkie/releases/") {
					t.Fatalf("curl call %q is not an https call to the Release with -f", c)
				}
			}
			bundle, _, _ := strings.Cut(strings.TrimPrefix(res.walkie, want), " got ")
			if _, err := os.Stat(filepath.Dir(bundle)); !os.IsNotExist(err) {
				t.Fatalf("the temp folder %s is still there", filepath.Dir(bundle))
			}
		})
	}
}

// Anything short of this machine's archive of the newest x.y.z Release, over https and
// matching its sum, ends before the wizard runs, with a message and a nonzero exit.
func TestInstallScriptNeverReachesTheWizardOnABadRelease(t *testing.T) {
	tty := filepath.Join(t.TempDir(), "tty")
	if err := os.WriteFile(tty, []byte("go\n"), 0644); err != nil {
		t.Fatal(err)
	}
	const latest = "https://github.com/iyay/walkie/releases/tag/v"
	for _, tc := range []struct {
		name     string
		redirect string
		prepare  func(t *testing.T, dir string)
		tools    []string
		say      string
	}{
		{name: "lookup fails", redirect: "", say: "could not find"},
		{name: "two part version", redirect: latest + "1.2", say: "not a version"},
		{name: "prerelease version", redirect: latest + "1.2.3-beta.1", say: "not a version"},
		{name: "letters in the version", redirect: latest + "1.2.3-beta", say: "not a version"},
		{name: "path in the version", redirect: latest + "1.2.3/../x", say: "not a version"},
		{name: "no archive", redirect: latest + "1.2.3", prepare: func(t *testing.T, dir string) {}, say: "download"},
		{name: "no sum file", redirect: latest + "1.2.3", prepare: func(t *testing.T, dir string) {
			name := putRelease(t, dir, "1.2.3", "linux/amd64")
			if err := os.Remove(filepath.Join(dir, name+".sha256")); err != nil {
				t.Fatal(err)
			}
		}, say: ".sha256"},
		{name: "sum does not match", redirect: latest + "1.2.3", prepare: func(t *testing.T, dir string) {
			name := putRelease(t, dir, "1.2.3", "linux/amd64")
			bad := strings.Repeat("0", 64) + "  " + name + "\n"
			if err := os.WriteFile(filepath.Join(dir, name+".sha256"), []byte(bad), 0644); err != nil {
				t.Fatal(err)
			}
		}, say: "does not match"},
		{name: "no sum tool", redirect: latest + "1.2.3", prepare: func(t *testing.T, dir string) {
			putRelease(t, dir, "1.2.3", "linux/amd64")
		}, tools: []string{"tar", "gzip", "cut", "mktemp", "rm", "cp", "cat"}, say: "shasum"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rel := t.TempDir()
			if tc.prepare != nil {
				tc.prepare(t, rel)
			}
			res := runInstallScript(t, scriptRun{
				system: "Linux", machine: "x86_64", home: t.TempDir(), tty: tty, curlDir: rel,
				redirect: tc.redirect, tools: tc.tools, env: []string{"WALKIE_TARGET=linux/amd64"},
			})
			if res.exitCode != 1 {
				t.Fatalf("exit %d, want 1\n%s", res.exitCode, res.said)
			}
			if !strings.Contains(res.said, tc.say) {
				t.Fatalf("said %q, want it to hold %q", res.said, tc.say)
			}
			if res.walkie != "" {
				t.Fatalf("the wizard ran: %q", res.walkie)
			}
		})
	}
}
