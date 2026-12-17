package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// fakeBuild stands in for release/build.sh: it writes a tiny archive and its checksum for the
// target it is given, and records whether it got the telemetry and feedback values.
const fakeBuild = `#!/bin/sh
set -eu
os=${TARGET%%/*}
arch=${TARGET##*/}
stage=$OUT/stage-$os-$arch
mkdir -p "$stage"
printf '#!/bin/sh\necho "ran %s $*" >> "$WALKIE_FAKE_LOG"\n' "$TARGET" > "$stage/walkie"
chmod +x "$stage/walkie"
archive=$OUT/walkie_${VERSION}_${os}_${arch}.tar.gz
tar -C "$stage" -czf "$archive" .
printf '%s  %s\n' "$(shasum -a 256 "$archive" | cut -d' ' -f1)" "$(basename "$archive")" > "$archive.sha256"
echo "build $TARGET $VERSION telemetry=${WALKIE_TELEMETRY_ENDPOINT:-none} feedback=${WALKIE_FEEDBACK_ENDPOINT:-none}:${WALKIE_FEEDBACK_TOKEN:-none}" >> "$WALKIE_FAKE_LOG"
`

// fakeExport stands in for publish/export.sh: it logs each call, and fails the dry run or
// the real export when the test asks.
const fakeExport = `#!/bin/sh
echo "export $*" >> "$WALKIE_FAKE_LOG"
case " $* " in
*" --dry-run "*) [ -z "${WALKIE_FAKE_DRY_FAILS:-}" ] ;;
*) [ -z "${WALKIE_FAKE_EXPORT_FAILS:-}" ] ;;
esac
`

// releaseRig is a small Git repository holding the two release scripts, a fake build, a state
// folder with a feedback setup, and a bin folder with stub rclone and uname.
type releaseRig struct {
	t                          *testing.T
	repo, state, bin, out, log string
	home                       string
	env                        []string
}

func newReleaseRig(t *testing.T) *releaseRig {
	t.Helper()
	r := &releaseRig{t: t, repo: t.TempDir(), state: t.TempDir(), bin: t.TempDir(), out: t.TempDir(), home: t.TempDir()}
	r.log = filepath.Join(t.TempDir(), "ran.log")
	release := filepath.Join(r.repo, "walkie", "release")
	os.MkdirAll(release, 0755)
	for _, name := range []string{"beta-release.sh", "beta-installer.sh"} {
		data, err := os.ReadFile(filepath.Join("../../..", "release", name))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(release, name), data, 0755)
	}
	os.WriteFile(filepath.Join(release, "build.sh"), []byte(fakeBuild), 0755)
	r.git("init", "-q")
	r.git("add", ".")
	r.git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "release scripts")
	os.MkdirAll(filepath.Join(r.state, "feedback"), 0700)
	os.WriteFile(filepath.Join(r.state, "feedback", "config.json"), []byte(`{"endpoint":"https://collector.example.invalid/exec","token":"test-only-token"}`), 0600)
	r.stub("rclone", "echo \"rclone $*\" >> \"$WALKIE_FAKE_LOG\"\n[ \"$1\" = link ] && echo \"https://drive.google.com/open?id=FAKEID123\"\nexit 0\n")
	r.stub("uname", "case \"$1\" in -s) echo Darwin;; -m) echo arm64;; *) echo Darwin;; esac\n")
	return r
}

func (r *releaseRig) git(args ...string) {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.repo}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// publish gives the rig what the private repo has for the public export: the stand-in
// export, an origin whose main is this commit and, when tagged, a published tag on it.
func (r *releaseRig) publish(tagged bool) {
	r.t.Helper()
	os.MkdirAll(filepath.Join(r.repo, "publish"), 0755)
	os.WriteFile(filepath.Join(r.repo, "publish", "export.sh"), []byte(fakeExport), 0755)
	r.git("add", ".")
	r.git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "publish stand-in")
	origin := r.t.TempDir()
	r.git("init", "-q", "--bare", origin)
	r.git("remote", "add", "origin", origin)
	r.git("push", "-q", "origin", "HEAD:refs/heads/main")
	if tagged {
		r.git("tag", "published/0.1.0")
		r.git("push", "-q", "origin", "refs/tags/published/0.1.0")
	}
	r.git("fetch", "-q", "origin")
}

func (r *releaseRig) head() string {
	r.t.Helper()
	out, err := exec.Command("git", "-C", r.repo, "rev-parse", "HEAD").Output()
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func (r *releaseRig) stub(name, body string) {
	os.WriteFile(filepath.Join(r.bin, name), []byte("#!/bin/sh\n"+body), 0755)
}

// run runs beta-release.sh with the flags given and returns its output and the log.
func (r *releaseRig) run(args ...string) (string, string, error) {
	r.t.Helper()
	cmd := exec.Command("sh", append([]string{filepath.Join(r.repo, "walkie", "release", "beta-release.sh")}, args...)...)
	cmd.Env = append(os.Environ(),
		"HOME="+r.home, "PATH="+r.bin+":/usr/bin:/bin:/usr/sbin:/sbin",
		"WALKIE_STATE="+r.state, "WALKIE_BETA_DIR="+r.out, "WALKIE_FAKE_LOG="+r.log, "WALKIE_LINK_WAIT=1")
	cmd.Env = append(cmd.Env, r.env...)
	out, err := cmd.CombinedOutput()
	ran, _ := os.ReadFile(r.log)
	return string(out), string(ran), err
}

var betaVersion = regexp.MustCompile(`0\.1\.52-beta\.[0-9]{12}\.g[0-9a-f]{8}`)

// With no flags it builds every beta target with the telemetry and feedback this machine
// uses, packs one installer, and neither updates this machine nor uploads.
func TestBetaReleaseBuildsAndPacks(t *testing.T) {
	r := newReleaseRig(t)
	said, ran, err := r.run()
	if err != nil {
		t.Fatalf("beta-release: %v\n%s", err, said)
	}
	version := betaVersion.FindString(said)
	if version == "" {
		t.Fatalf("no beta version in %q", said)
	}
	for _, target := range []string{"darwin/arm64", "linux/arm64", "linux/amd64"} {
		want := "build " + target + " " + version + " telemetry=https://collector.example.invalid/exec feedback=https://collector.example.invalid/exec:test-only-token"
		if !strings.Contains(ran, want) {
			t.Errorf("no %q in\n%s", want, ran)
		}
	}
	if strings.Contains(ran, "darwin/amd64") || strings.Contains(ran, "rclone") || strings.Contains(ran, "ran ") {
		t.Fatalf("built Intel, uploaded or installed without being asked:\n%s", ran)
	}
	installer := filepath.Join(r.out, version, "walkie-beta-install.sh")
	if _, err := os.Stat(installer); err != nil || !strings.Contains(said, installer) {
		t.Fatalf("no installer at %s: %v\n%s", installer, err, said)
	}
}

// --upload puts the installer on the remote, over the same file, and prints the one line a
// tester runs, built from the shared link. The line uses Drive's direct download with the
// scan warning confirmed: the older uc link answers a script with an HTML warning page.
func TestBetaReleaseUploads(t *testing.T) {
	r := newReleaseRig(t)
	said, ran, err := r.run("--upload")
	if err != nil {
		t.Fatalf("beta-release: %v\n%s", err, said)
	}
	version := betaVersion.FindString(said)
	installer := filepath.Join(r.out, version, "walkie-beta-install.sh")
	if !strings.Contains(ran, "rclone copyto "+installer+" gdrive:walkie-beta/walkie-beta-install.sh") || !strings.Contains(ran, "rclone link gdrive:walkie-beta/walkie-beta-install.sh") {
		t.Fatalf("upload ran %q", ran)
	}
	line := `curl -fL -o walkie-beta-install.sh "https://drive.usercontent.google.com/download?id=FAKEID123&export=download&confirm=t" && sh walkie-beta-install.sh`
	if !strings.Contains(said, line) {
		t.Fatalf("no tester line in\n%s", said)
	}
}

// --local updates this machine with the new installer before anything is uploaded, and a
// failed local update stops the upload.
func TestBetaReleaseUpdatesThisMachineFirst(t *testing.T) {
	r := newReleaseRig(t)
	r.home = installedHome(t, 0, false)
	said, ran, err := r.run("--local", "--upload")
	if err != nil {
		t.Fatalf("beta-release: %v\n%s", err, said)
	}
	update, upload := strings.Index(ran, "installed update --bundle"), strings.Index(ran, "rclone copyto")
	if update < 0 || upload < 0 || update > upload {
		t.Fatalf("want the local update before the upload:\n%s", ran)
	}

	failing := newReleaseRig(t)
	failing.home = installedHome(t, 0, true)
	said, ran, err = failing.run("--local", "--upload")
	if err == nil || strings.Contains(ran, "rclone") {
		t.Fatalf("a failed local update still uploaded: %v\n%s\n%s", err, said, ran)
	}
}

// Every refusal comes before any build: unknown flags, a repository with uncommitted
// changes, and an upload with no rclone.
func TestBetaReleaseRefusesBeforeBuilding(t *testing.T) {
	cases := map[string]struct {
		tune func(r *releaseRig)
		args []string
		want string
	}{
		"unknown flag": {args: []string{"--everything"}, want: "usage"},
		"uncommitted change": {
			tune: func(r *releaseRig) {
				os.WriteFile(filepath.Join(r.repo, "walkie", "release", "build.sh"), []byte(fakeBuild+"# changed\n"), 0755)
			},
			want: "uncommitted",
		},
		"no rclone": {
			tune: func(r *releaseRig) { os.Remove(filepath.Join(r.bin, "rclone")) },
			args: []string{"--upload"},
			want: "rclone config",
		},
		"a commit that is not origin/main, with the export on": {
			tune: func(r *releaseRig) {
				r.publish(true)
				r.git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "local only")
			},
			args: []string{"--upload"},
			want: "origin/main",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newReleaseRig(t)
			if tc.tune != nil {
				tc.tune(r)
			}
			said, ran, err := r.run(tc.args...)
			if err == nil || !strings.Contains(said, tc.want) || strings.Contains(ran, "build ") {
				t.Fatalf("err %v, said %q, ran %q", err, said, ran)
			}
		})
	}
}

// A machine with no feedback setup still gets a beta, without built-in feedback, and is told.
func TestBetaReleaseWithoutFeedback(t *testing.T) {
	r := newReleaseRig(t)
	os.Remove(filepath.Join(r.state, "feedback", "config.json"))
	said, ran, err := r.run()
	if err != nil {
		t.Fatalf("beta-release: %v\n%s", err, said)
	}
	if !strings.Contains(said, "no built-in feedback") || !strings.Contains(ran, "telemetry=none feedback=none:none") {
		t.Fatalf("said %q, ran %q", said, ran)
	}
}

// With publish/ and a first export done, --upload checks the export with a dry run before
// the build and runs it after the upload, both on the commit it built.
func TestBetaReleaseExportsAroundTheUpload(t *testing.T) {
	r := newReleaseRig(t)
	r.publish(true)
	said, ran, err := r.run("--upload")
	if err != nil {
		t.Fatalf("beta-release: %v\n%s", err, said)
	}
	export := "export " + betaVersion.FindString(said) + " --commit " + r.head()
	dry, build := strings.Index(ran, export+" --dry-run\n"), strings.Index(ran, "build ")
	upload, real := strings.Index(ran, "rclone copyto"), strings.Index(ran, export+"\n")
	if dry < 0 || dry > build || upload < 0 || real < upload {
		t.Fatalf("want the dry run before the build and the export after the upload:\n%s", ran)
	}
}

// A failed dry run stops the release before the build. A failed export after the upload
// keeps the upload, exits non-zero and prints the command to run again. Each case builds its
// own release rig, so each is a subtest that stays under the 2 s limit of test.sh.
func TestBetaReleaseStopsOnAFailedExport(t *testing.T) {
	t.Run("dry run fails", func(t *testing.T) {
		r := newReleaseRig(t)
		r.publish(true)
		r.env = []string{"WALKIE_FAKE_DRY_FAILS=1"}
		said, ran, err := r.run("--upload")
		if err == nil || strings.Contains(ran, "build ") || strings.Contains(ran, "rclone") {
			t.Fatalf("a failed dry run went on: %v\n%s\n%s", err, said, ran)
		}
	})
	t.Run("export after the upload fails", func(t *testing.T) {
		r := newReleaseRig(t)
		r.publish(true)
		r.env = []string{"WALKIE_FAKE_EXPORT_FAILS=1"}
		said, ran, err := r.run("--upload")
		again := "publish/export.sh " + betaVersion.FindString(said) + " --commit " + r.head()
		if err == nil || !strings.Contains(ran, "rclone copyto") || !strings.Contains(said, again) {
			t.Fatalf("want an error, the upload kept and %q:\n%v\n%s\n%s", again, err, said, ran)
		}
	})
}

// No export call happens with WALKIE_PUBLISH=0, before the first export, in a repo with no
// publish/ (the public one), or without --upload.
func TestBetaReleaseSkipsTheExport(t *testing.T) {
	cases := map[string]struct {
		tune func(r *releaseRig)
		args []string
		said string
	}{
		"WALKIE_PUBLISH=0":    {tune: func(r *releaseRig) { r.publish(true); r.env = []string{"WALKIE_PUBLISH=0"} }, args: []string{"--upload"}},
		"no published tag":    {tune: func(r *releaseRig) { r.publish(false) }, args: []string{"--upload"}, said: "first export has not run"},
		"no publish folder":   {args: []string{"--upload"}},
		"no upload asked for": {tune: func(r *releaseRig) { r.publish(true) }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newReleaseRig(t)
			if tc.tune != nil {
				tc.tune(r)
			}
			said, ran, err := r.run(tc.args...)
			if err != nil || strings.Contains(ran, "export ") || !strings.Contains(said, tc.said) {
				t.Fatalf("err %v, said %q, ran %q", err, said, ran)
			}
		})
	}
}
