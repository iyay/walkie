package releases

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/platform"
)

// buildRelease runs the release script for one target into a temporary output folder.
func buildRelease(t *testing.T, version, target string) (string, string) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go toolchain to build a package with")
	}
	combined, err := runReleaseBuild(t.TempDir(), version, target)
	if err != nil {
		t.Fatalf("release/build.sh: %v\n%s", err, combined)
	}
	lines := strings.Split(strings.TrimSpace(string(combined)), "\n")
	return lines[0], lines[len(lines)-1]
}

// runReleaseBuild runs release/build.sh into out and gives back what it printed. A value in
// env comes last, so it wins over the ones set here.
func runReleaseBuild(out, version, target string, env ...string) ([]byte, error) {
	script := filepath.Join("../../..", "release", "build.sh")
	cmd := exec.Command("sh", script)
	cmd.Env = append(os.Environ(),
		"VERSION="+version,
		"TARGET="+target,
		"OUT="+out,
		// A package built on this machine must not pretend the Swift helpers were compiled.
		"SKIP_HELPERS=1",
	)
	cmd.Env = append(cmd.Env, env...)
	return cmd.CombinedOutput()
}

// archiveEntries lists the names inside one release archive.
func archiveEntries(t *testing.T, path string) map[string]*tar.Header {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	out := map[string]*tar.Header{}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("archive: %v", err)
		}
		name := strings.TrimPrefix(filepath.Clean(hdr.Name), "./")
		out[name] = hdr
	}
}

// speechToolStubs stand in for the tools release/build.sh needs for a darwin release, so the
// script runs on any machine and compiles nothing.
var speechToolStubs = map[string]string{
	// The application is never run here, so any file at the -o path will do.
	"go": `#!/bin/sh
while [ $# -gt 1 ]; do
  [ "$1" != -o ] || echo stand-in > "$2"
  shift
done
`,
	// The helper it makes passes the two checks the script runs on the real one. A source file
	// that is not there stops it, as it stops the real compiler.
	"swiftc": `#!/bin/sh
while [ $# -gt 0 ]; do
  case $1 in *.swift) [ -f "$1" ] || exit 1 ;; esac
  if [ "$1" = -o ]; then
    usage='# NSSpeechRecognitionUsageDescription'
    [ -z "$NO_USAGE_TEXT" ] || usage=
    printf '#!/bin/sh\n%s\necho disclaimed\n' "$usage" > "$2"
    chmod +x "$2"
  fi
  shift
done
`,
	// Signing leaves a mark in the file, and only a marked file reads back as signed.
	"codesign": `#!/bin/sh
for helper; do :; done
case $1 in
  -f) [ -z "$SIGN_FAILS" ] || exit 1
      echo '# signed' >> "$helper" ;;
  -dv) grep -qx '# signed' "$helper" && echo Identifier=dev.walkie.transcribe >&2 ;;
  -d) echo 'designated => identifier "dev.walkie.transcribe"' ;;
esac
`,
}

// macOS forgets the Speech answer of a helper that is not signed by name, so no darwin release
// may leave the script with an unsigned one.
func TestReleaseSignsTheSpeechHelper(t *testing.T) {
	stubs := t.TempDir()
	for name, script := range speechToolStubs {
		if err := os.WriteFile(filepath.Join(stubs, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, env, says string
	}{
		{name: "signed", env: "SIGN_FAILS="},
		{name: "signing fails", env: "SIGN_FAILS=1", says: "codesign could not sign"},
		{name: "no usage text", env: "NO_USAGE_TEXT=1", says: "the speech helper has no Speech usage text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			said, err := runReleaseBuild(out, "9.9.9", "darwin/arm64",
				"PATH="+stubs+string(os.PathListSeparator)+os.Getenv("PATH"),
				"SKIP_HELPERS=", "SIGN_FAILS=", "NO_USAGE_TEXT=", tc.env,
				// A collector named on this machine has no part in this check.
				"WALKIE_TELEMETRY_ENDPOINT=", "WALKIE_FEEDBACK_ENDPOINT=", "WALKIE_FEEDBACK_TOKEN=")
			archives, _ := filepath.Glob(filepath.Join(out, "*.tar.gz"))
			if tc.says != "" {
				if err == nil || len(archives) != 0 || !strings.Contains(string(said), tc.says) {
					t.Fatalf("%s: err %v, archives %v, said %q", tc.name, err, archives, said)
				}
				return
			}
			if err != nil || len(archives) != 1 {
				t.Fatalf("release/build.sh: err %v, archives %v, said %q", err, archives, said)
			}
			if helper := readArchiveFile(t, archives[0], "helpers/walkie-transcribe"); !strings.Contains(string(helper), "\n# signed\n") {
				t.Fatalf("the packaged speech helper is not the signed one: %q", helper)
			}
			// The other helper ships too; reading it fails the test when the archive lacks it.
			readArchiveFile(t, archives[0], "helpers/post-return")
		})
	}
}

func TestReleasePackaging(t *testing.T) {
	archive, sum := buildRelease(t, "9.9.9", CurrentTarget())
	if sum == "" || len(sum) != 64 {
		t.Fatalf("release checksum %q", sum)
	}
	entries := archiveEntries(t, archive)
	// The application, the thin integrations and the manifest are in the package.
	for _, want := range []string{"walkie", "manifest.json", "README.md", "SKILL.md", "integrations/opencode/walkie.ts", "integrations/claude/walkie-ask-guard.sh", "integrations/claude/walkie-watch-guard.sh", "integrations/claude/walkie-resume-hint.sh", "integrations/claude/walkie-channel-hint.sh", "integrations/codex/walkie-ask-guard.sh", "integrations/omp/walkie.ts", "integrations/pi/walkie.ts"} {
		if _, ok := entries[want]; !ok {
			t.Fatalf("package lacks %s; has %v", want, keysOf(entries))
		}
	}
	// Nothing private, nothing from the repository's planning data, and no zsh runtime.
	for name := range entries {
		for _, bad := range []string{"state/", ".acta/", "credentials", "meow.db", "self", "sent-ids", "scripts/"} {
			if strings.Contains(name, bad) {
				t.Fatalf("package holds %s, which no release may carry", name)
			}
		}
		if entries[name].Typeflag == tar.TypeSymlink || entries[name].Typeflag == tar.TypeLink {
			t.Fatalf("package holds a link: %s", name)
		}
	}
	// The harness icons travel inside the binary, so a package never ships them as loose files.
	for name := range entries {
		if strings.Contains(name, "assets/harness") {
			t.Fatalf("package ships a bundled icon as a file: %s", name)
		}
	}
	// The manifest names the version, the target and what the machine needs.
	manifest := readArchiveFile(t, archive, "manifest.json")
	var m struct {
		Name    string   `json:"name"`
		Version string   `json:"version"`
		Target  string   `json:"target"`
		Helpers []string `json:"helpers"`
		Runtime struct {
			Go   bool `json:"go"`
			Zsh  bool `json:"zsh"`
			Curl bool `json:"curl"`
		} `json:"runtime"`
		Optional map[string]string `json:"optional"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("manifest: %v\n%s", err, manifest)
	}
	if m.Name != "walkie" || m.Version != "9.9.9" || m.Target != CurrentTarget() {
		t.Fatalf("manifest %+v", m)
	}
	// The application itself reports the version it was built with, not only the manifest.
	bin := filepath.Join(t.TempDir(), "walkie")
	if err := os.WriteFile(bin, readArchiveFile(t, archive, "walkie"), 0700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "version").CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "walkie 9.9.9" {
		t.Fatalf("the packaged walkie says its version is %q (%v)", out, err)
	}
	// The packaged binary knows its daemon. A socket path has a length limit, so the folder is
	// short. The test holds the daemon lock first, so no real daemon can start here.
	dir, err := os.MkdirTemp("/tmp", "wr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	release, err := platform.DaemonLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, bin, "daemon", dir, "123").CombinedOutput(); err != nil || !strings.Contains(string(out), "another walkie daemon already serves "+dir) {
		t.Fatalf("the packaged walkie daemon said %q (%v)", out, err)
	}
	if m.Runtime.Go || m.Runtime.Zsh || m.Runtime.Curl {
		t.Fatalf("a release must need no runtime tools: %+v", m.Runtime)
	}
	for _, want := range []string{"ffmpeg", "macos", "linux"} {
		if m.Optional[want] == "" {
			t.Fatalf("manifest does not name the %s requirement", want)
		}
	}
	// Walkie no longer reads documents; the agent does. So the release must not ask for pdftotext.
	if _, ok := m.Optional["pdftotext"]; ok {
		t.Fatalf("manifest still names pdftotext: %+v", m.Optional)
	}
}

// An Intel Mac build ships helpers made for the wrong processor, so the script must refuse to
// make one at all, before it writes anything.
func TestReleaseBuildRefusesAnIntelMac(t *testing.T) {
	out := filepath.Join(t.TempDir(), "dist")
	cmd := exec.Command("sh", filepath.Join("../../..", "release", "build.sh"))
	cmd.Env = append(os.Environ(), "VERSION=9.9.9", "TARGET=darwin/amd64", "OUT="+out, "SKIP_HELPERS=1")
	said, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 || !strings.Contains(string(said), "unsupported target: darwin/amd64") {
		t.Fatalf("release/build.sh for darwin/amd64: err %v, said %q", err, said)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("the refused build still wrote to %s: %v", out, err)
	}
}

// readArchiveFile returns one file's bytes from a release archive.
func readArchiveFile(t *testing.T, path, name string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			t.Fatalf("archive has no %s", name)
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimPrefix(filepath.Clean(hdr.Name), "./") == name {
			data, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			return data
		}
	}
}

func keysOf(m map[string]*tar.Header) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// telemetryStatusOf runs a packaged walkie and asks it whether telemetry is on.
func telemetryStatusOf(t *testing.T, archive string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "walkie")
	if err := os.WriteFile(bin, readArchiveFile(t, archive, "walkie"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "telemetry", "status")
	cmd.Env = append(os.Environ(), "WALKIE_STATE="+t.TempDir(), "DO_NOT_TRACK=", "WALKIE_TELEMETRY=")
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// A release has the collector only when WALKIE_TELEMETRY_ENDPOINT names it at build time.
func TestReleaseBuildsTheTelemetryEndpointOnlyWhenSet(t *testing.T) {
	t.Setenv("WALKIE_TELEMETRY_ENDPOINT", "")
	without, _ := buildRelease(t, "9.9.9", CurrentTarget())
	if got := telemetryStatusOf(t, without); !strings.Contains(got, "telemetry: off (no endpoint in this build)") {
		t.Fatalf("a release built without the endpoint says %q", got)
	}
	t.Setenv("WALKIE_TELEMETRY_ENDPOINT", telemetryTestEndpoint)
	with, _ := buildRelease(t, "9.9.9", CurrentTarget())
	if got := telemetryStatusOf(t, with); !strings.Contains(got, "telemetry: on (setting)") {
		t.Fatalf("a release built with the endpoint says %q", got)
	}
}

// feedbackStatusOf runs a packaged walkie and asks which feedback setup it has.
func feedbackStatusOf(t *testing.T, archive string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "walkie")
	if err := os.WriteFile(bin, readArchiveFile(t, archive, "walkie"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "feedback", "status")
	cmd.Env = append(os.Environ(), "WALKIE_STATE="+t.TempDir())
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// A release has built-in feedback only when both WALKIE_FEEDBACK_ENDPOINT and
// WALKIE_FEEDBACK_TOKEN are set at build time, and the status never shows the token.
func TestReleaseBuildsFeedbackOnlyWhenBothValuesAreSet(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, token, telemetry, want string
	}{
		{"both", feedbackBuiltInTestEndpoint, feedbackBuiltInTestToken, telemetryTestEndpoint, "Feedback source: built in"},
		{"endpoint only", feedbackBuiltInTestEndpoint, "", "", "Feedback source: none"},
		{"token only", "", feedbackBuiltInTestToken, "", "Feedback source: none"},
		{"neither", "", "", "", "Feedback source: none"},
		// A collector outside workers.dev ships a release whose feedback or counts go nowhere.
		{"apps script feedback", "https://script.google.com/macros/s/test/exec", feedbackBuiltInTestToken, "", "WALKIE_FEEDBACK_ENDPOINT"},
		{"http feedback", "http://built-in.example.workers.dev/", feedbackBuiltInTestToken, "", "WALKIE_FEEDBACK_ENDPOINT"},
		{"feedback with a query", feedbackBuiltInTestEndpoint + "?token=x", feedbackBuiltInTestToken, "", "WALKIE_FEEDBACK_ENDPOINT"},
		{"apps script telemetry", "", "", "https://script.google.com/macros/s/test/exec", "WALKIE_TELEMETRY_ENDPOINT"},
		{"http telemetry", "", "", "http://telemetry.example.workers.dev/", "WALKIE_TELEMETRY_ENDPOINT"},
		{"telemetry with a query", "", "", telemetryTestEndpoint + "?day=x", "WALKIE_TELEMETRY_ENDPOINT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WALKIE_FEEDBACK_ENDPOINT", tc.endpoint)
			t.Setenv("WALKIE_FEEDBACK_TOKEN", tc.token)
			t.Setenv("WALKIE_TELEMETRY_ENDPOINT", tc.telemetry)
			if strings.HasPrefix(tc.want, "WALKIE_") {
				out := t.TempDir()
				combined, err := runReleaseBuild(out, "9.9.9", CurrentTarget())
				left, _ := os.ReadDir(out)
				if err == nil || !strings.Contains(string(combined), tc.want) || len(left) != 0 {
					t.Fatalf("a release built with %s: %v, left %d files, said %q", tc.name, err, len(left), combined)
				}
				return
			}
			archive, _ := buildRelease(t, "9.9.9", CurrentTarget())
			got := feedbackStatusOf(t, archive)
			if !strings.Contains(got, tc.want) || strings.Contains(got, feedbackBuiltInTestToken) {
				t.Fatalf("a release built with %s says %q", tc.name, got)
			}
		})
	}
}

const telemetryTestEndpoint = "https://telemetry.example.workers.dev/"

const feedbackBuiltInTestEndpoint = "https://built-in.example.workers.dev/"

const feedbackBuiltInTestToken = "built-in-fake-feedback-token-not-a-secret"
