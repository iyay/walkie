package app

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeArchive writes a release archive for one target whose walkie only records how it was
// run, plus the .sha256 file build.sh writes next to it.
func fakeArchive(t *testing.T, dir, version, target string) string {
	t.Helper()
	os_, arch, _ := strings.Cut(target, "/")
	path := filepath.Join(dir, fmt.Sprintf("walkie_%s_%s_%s.tar.gz", version, os_, arch))
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	body := "#!/bin/sh\necho \"ran " + target + " $*\" >> \"$WALKIE_FAKE_LOG\"\n"
	if err := tw.WriteHeader(&tar.Header{Name: "./walkie", Mode: 0755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	tw.Write([]byte(body))
	tw.Close()
	gz.Close()
	f.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if err := os.WriteFile(path+".sha256", []byte(hex.EncodeToString(sum[:])+"  "+filepath.Base(path)+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

// makeInstaller runs release/beta-installer.sh over the archives and returns what it said.
func makeInstaller(t *testing.T, out string, archives ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{filepath.Join("../../..", "release", "beta-installer.sh")}, archives...)...)
	cmd.Env = append(os.Environ(), "OUT="+out)
	got, err := cmd.CombinedOutput()
	return string(got), err
}

// runInstaller runs the installer the way a tester does, sh <file>, on a machine whose uname
// says system and machine. It returns the output and what each fake walkie recorded.
func runInstaller(t *testing.T, installer, system, machine string) (string, string, error) {
	t.Helper()
	return runInstallerIn(t, installer, system, machine, t.TempDir())
}

// runInstallerIn is runInstaller with the tester's home named, so a test can put an installed
// walkie there first.
func runInstallerIn(t *testing.T, installer, system, machine, home string, env ...string) (string, string, error) {
	t.Helper()
	stub := t.TempDir()
	uname := "#!/bin/sh\ncase \"$1\" in -s) echo " + system + ";; -m) echo " + machine + ";; *) echo " + system + ";; esac\n"
	if err := os.WriteFile(filepath.Join(stub, "uname"), []byte(uname), 0755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "ran.log")
	cmd := exec.Command("sh", installer)
	cmd.Env = append(append(os.Environ(), "HOME="+home, "PATH="+stub+":"+os.Getenv("PATH"), "WALKIE_FAKE_LOG="+log, "WALKIE_LINK_WAIT=1"), env...)
	got, err := cmd.CombinedOutput()
	ran, _ := os.ReadFile(log)
	return string(got), string(ran), err
}

func allTargets(t *testing.T, dir, version string) []string {
	var archives []string
	for _, target := range []string{"darwin/arm64", "linux/arm64", "linux/amd64"} {
		archives = append(archives, fakeArchive(t, dir, version, target))
	}
	return archives
}

// One file serves every supported machine: it picks the archive for the machine it runs on
// and starts that walkie's install wizard with the archive as the bundle.
func TestBetaInstallerPicksTheArchiveForThisMachine(t *testing.T) {
	dir := t.TempDir()
	out := t.TempDir()
	if said, err := makeInstaller(t, out, allTargets(t, dir, "0.2.0-beta.1")...); err != nil {
		t.Fatalf("make installer: %v\n%s", err, said)
	}
	installer := filepath.Join(out, "walkie-beta-install.sh")
	for _, tc := range []struct{ system, machine, target string }{
		{"Darwin", "arm64", "darwin/arm64"},
		{"Linux", "aarch64", "linux/arm64"},
		{"Linux", "arm64", "linux/arm64"},
		{"Linux", "x86_64", "linux/amd64"},
	} {
		t.Run(tc.system+" "+tc.machine, func(t *testing.T) {
			said, ran, err := runInstaller(t, installer, tc.system, tc.machine)
			if err != nil {
				t.Fatalf("installer: %v\n%s", err, said)
			}
			os_, arch, _ := strings.Cut(tc.target, "/")
			want := "ran " + tc.target + " install --bundle "
			if !strings.HasPrefix(ran, want) || !strings.HasSuffix(strings.TrimSpace(ran), "walkie_0.2.0-beta.1_"+os_+"_"+arch+".tar.gz") || strings.Count(ran, "ran ") != 1 {
				t.Fatalf("ran %q, want one install of the %s archive", ran, tc.target)
			}
			// The unpacked copy is gone once the wizard ends.
			bundle := strings.TrimSpace(strings.TrimPrefix(ran, want))
			if _, err := os.Stat(bundle); !os.IsNotExist(err) {
				t.Fatalf("the unpacked bundle %s is still there", bundle)
			}
		})
	}
}

// A machine walkie does not support, or one this file has no build for, gets a plain reason
// and nothing runs.
func TestBetaInstallerRefusesAMachineItCannotServe(t *testing.T) {
	dir := t.TempDir()
	out := t.TempDir()
	// The file holds an Intel Mac archive too, so the Intel Mac row shows the refusal comes
	// before any archive is picked.
	archives := []string{fakeArchive(t, dir, "0.2.0-beta.1", "darwin/arm64"), fakeArchive(t, dir, "0.2.0-beta.1", "darwin/amd64")}
	if said, err := makeInstaller(t, out, archives...); err != nil {
		t.Fatalf("make installer: %v\n%s", err, said)
	}
	installer := filepath.Join(out, "walkie-beta-install.sh")
	for _, tc := range []struct{ system, machine, want string }{
		{"FreeBSD", "amd64", "not supported"},
		{"Darwin", "ppc", "not supported"},
		{"Darwin", "x86_64", "does not run on Intel Macs yet"},
		{"Linux", "x86_64", "has no build for linux/amd64"},
	} {
		said, ran, err := runInstaller(t, installer, tc.system, tc.machine)
		if err == nil || !strings.Contains(said, tc.want) || ran != "" {
			t.Fatalf("%s %s: err %v, said %q, ran %q", tc.system, tc.machine, err, said, ran)
		}
	}
}

// An archive whose bytes do not match its checksum never runs, whether the mismatch is there
// when the file is made or appears in the file afterwards.
func TestBetaInstallerChecksEveryArchive(t *testing.T) {
	dir := t.TempDir()
	archive := fakeArchive(t, dir, "0.2.0-beta.1", "darwin/arm64")
	good, _ := os.ReadFile(archive + ".sha256")
	bad := strings.Repeat("0", 64) + string(good[64:])
	os.WriteFile(archive+".sha256", []byte(bad), 0644)
	if said, err := makeInstaller(t, t.TempDir(), archive); err == nil || !strings.Contains(said, "checksum") {
		t.Fatalf("a wrong checksum was packed: %v\n%s", err, said)
	}
	os.WriteFile(archive+".sha256", good, 0644)
	out := t.TempDir()
	if said, err := makeInstaller(t, out, archive); err != nil {
		t.Fatalf("make installer: %v\n%s", err, said)
	}
	installer := filepath.Join(out, "walkie-beta-install.sh")
	data, _ := os.ReadFile(installer)
	sum := string(good[:64])
	if !strings.Contains(string(data), sum) {
		t.Fatal("the installer does not carry the checksum")
	}
	os.WriteFile(installer, []byte(strings.Replace(string(data), sum, strings.Repeat("f", 64), 1)), 0644)
	said, ran, err := runInstaller(t, installer, "Darwin", "arm64")
	if err == nil || !strings.Contains(said, "checksum") || ran != "" {
		t.Fatalf("a changed archive ran: err %v, said %q, ran %q", err, said, ran)
	}
}

// The file is made only from a clean set: at least one archive, each with its checksum, all
// of one version.
func TestBetaInstallerRefusesABadSet(t *testing.T) {
	dir := t.TempDir()
	a := fakeArchive(t, dir, "0.2.0-beta.1", "darwin/arm64")
	b := fakeArchive(t, dir, "0.2.0-beta.2", "linux/amd64")
	c := fakeArchive(t, t.TempDir(), "0.2.0-beta.1", "linux/arm64")
	os.Remove(c + ".sha256")
	for name, args := range map[string][]string{
		"no archive":       nil,
		"two versions":     {a, b},
		"no checksum file": {a, c},
		"not an archive":   {filepath.Join(dir, "notes.txt")},
	} {
		out := t.TempDir()
		said, err := makeInstaller(t, out, args...)
		if err == nil {
			t.Fatalf("%s: made an installer\n%s", name, said)
		}
		if _, statErr := os.Stat(filepath.Join(out, "walkie-beta-install.sh")); !os.IsNotExist(statErr) {
			t.Fatalf("%s: left an installer behind", name)
		}
	}
}

// installedHome is a home where walkie is already installed: its walkie records each command
// and answers ls, status and daemon status the way a linked install does. watched is the
// session the ls output shows as watched, 0 for none. failUpdate makes the update fail.
func installedHome(t *testing.T, watched int, failUpdate bool) string {
	t.Helper()
	home := t.TempDir()
	for _, dir := range []string{".local/bin", ".local/share/walkie"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(home, ".local/share/walkie/state.json"), []byte("{}"), 0644)
	ls := "@1 · skills · harness Claude Code · last seen 04:23 · paused · waiting resume · watching no"
	if watched != 0 {
		ls += fmt.Sprintf("\\n@%d · sales · harness OMP · last seen 06:44 · watching yes", watched)
	}
	update := "exit 0"
	if failUpdate {
		update = "echo \"walkie: the bundle is damaged\" >&2; exit 1"
	}
	// A call that still carries a workspace scope, or a harness identity walkie turns into
	// one, is marked, so a test sees which steps a scoped shell would have narrowed.
	// WALKIE_FAKE_STOP_FAIL makes stop fail the way a refused stop does.
	script := "#!/bin/sh\nscope=\nif [ -n \"${WALKIE_ROLE-}${WALKIE_WORKSPACE-}${WALKIE_HARNESS-}${CODEX_THREAD_ID-}${CODEX_SESSION_ID-}${PI_SESSION_ID-}${CLAUDECODE-}${CLAUDE_CODE_SESSION_ID-}\" ]; then scope=\" (scoped)\"; fi\n" +
		"echo \"installed $*$scope\" >> \"$WALKIE_FAKE_LOG\"\n" +
		"if [ \"$1\" = stop ] && [ -n \"${WALKIE_FAKE_STOP_FAIL-}\" ]; then echo \"session #$2 is in workspace sales, not skills; nothing done to it.\" >&2; exit 1; fi\n" +
		"case \"$1 $2\" in\n" +
		"  \"ls \") printf \"" + ls + "\\n\" ;;\n" +
		"  \"status \") echo \"walkie daemon: linked\" ;;\n" +
		"  \"daemon status\") echo \"daemon: answering\" ;;\n" +
		"  \"version \") echo \"walkie 0.1.51\" ;;\n" +
		"  \"update --bundle\") " + update + " ;;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(home, ".local/bin/walkie"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return home
}

// steps is what the installed walkie was asked to do, in order, with the bundle path cut to
// its file name.
func steps(ran string) []string {
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(ran), "\n") {
		line = strings.TrimPrefix(line, "installed ")
		if i := strings.Index(line, "--bundle "); i >= 0 {
			line = line[:i] + "--bundle " + filepath.Base(line[i+len("--bundle "):])
		}
		out = append(out, line)
	}
	return out
}

// On a machine that has walkie, the same file updates it: a watched session is paused, the
// daemon is stopped for the update and started again, and the session is resumed. The new
// walkie's install wizard never runs.
func TestBetaInstallerUpdatesAnInstalledWalkie(t *testing.T) {
	dir := t.TempDir()
	out := t.TempDir()
	if said, err := makeInstaller(t, out, fakeArchive(t, dir, "0.2.0-beta.1", "darwin/arm64")); err != nil {
		t.Fatalf("make installer: %v\n%s", err, said)
	}
	installer := filepath.Join(out, "walkie-beta-install.sh")
	for _, tc := range []struct {
		name    string
		watched int
		env     []string
		want    []string
		said    string
	}{
		{"nothing watched", 0, nil, []string{"ls", "daemon off", "update --bundle walkie_0.2.0-beta.1_darwin_arm64.tar.gz", "daemon on", "status", "daemon status", "version"}, ""},
		{"one session watched", 7, nil, []string{"ls", "stop 7", "daemon off", "update --bundle walkie_0.2.0-beta.1_darwin_arm64.tar.gz", "daemon on", "status", "daemon status", "resume 7", "version"}, ""},
		// An agent's shell carries a workspace scope. The update serves every session on the
		// machine, so its session steps must not keep that scope.
		{"run from a scoped agent shell", 7, []string{"WALKIE_ROLE=worker", "WALKIE_WORKSPACE=ws_skills"}, []string{"ls", "stop 7", "daemon off (scoped)", "update --bundle walkie_0.2.0-beta.1_darwin_arm64.tar.gz (scoped)", "daemon on (scoped)", "status (scoped)", "daemon status (scoped)", "resume 7", "version (scoped)"}, ""},
		// walkie also scopes a shell to the workspaces of the sessions its harness owns, which it
		// finds through the harness identity variables.
		{"run from a Claude Code agent shell", 7, []string{"CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=probe-6"}, []string{"ls", "stop 7", "daemon off (scoped)", "update --bundle walkie_0.2.0-beta.1_darwin_arm64.tar.gz (scoped)", "daemon on (scoped)", "status (scoped)", "daemon status (scoped)", "resume 7", "version (scoped)"}, ""},
		{"a stop that fails is named", 7, []string{"WALKIE_FAKE_STOP_FAIL=1"}, []string{"ls", "stop 7", "daemon off", "update --bundle walkie_0.2.0-beta.1_darwin_arm64.tar.gz", "daemon on", "status", "daemon status", "resume 7", "version"}, "walkie: session #7 was not paused: session #7 is in workspace sales, not skills; nothing done to it."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			said, ran, err := runInstallerIn(t, installer, "Darwin", "arm64", installedHome(t, tc.watched, false), tc.env...)
			if err != nil {
				t.Fatalf("installer: %v\n%s", err, said)
			}
			if tc.said != "" && !strings.Contains(said, tc.said) {
				t.Fatalf("installer said %q, want the line %q", said, tc.said)
			}
			if got := steps(ran); strings.Join(got, " | ") != strings.Join(tc.want, " | ") {
				t.Fatalf("ran %q\nwant %q", got, tc.want)
			}
			if strings.Contains(ran, "ran darwin/arm64") {
				t.Fatalf("the new walkie's wizard ran on an installed machine: %q", ran)
			}
		})
	}
}

// A failed update still brings the daemon back and resumes what it paused, and says it
// failed, so the tester is never left with walkie off.
func TestBetaInstallerFailedUpdateRestoresTheDaemon(t *testing.T) {
	dir := t.TempDir()
	out := t.TempDir()
	if said, err := makeInstaller(t, out, fakeArchive(t, dir, "0.2.0-beta.1", "darwin/arm64")); err != nil {
		t.Fatalf("make installer: %v\n%s", err, said)
	}
	said, ran, err := runInstallerIn(t, filepath.Join(out, "walkie-beta-install.sh"), "Darwin", "arm64", installedHome(t, 7, true))
	if err == nil || !strings.Contains(said, "the bundle is damaged") || !strings.Contains(said, "update failed") {
		t.Fatalf("a failed update passed or hid its reason: %v\n%s", err, said)
	}
	got := strings.Join(steps(ran), " | ")
	if !strings.Contains(got, "update --bundle walkie_0.2.0-beta.1_darwin_arm64.tar.gz | daemon on") || !strings.Contains(got, "resume 7") {
		t.Fatalf("after a failed update ran %q", got)
	}
}
