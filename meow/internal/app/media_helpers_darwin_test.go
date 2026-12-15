package app

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// speechRequirement is the designated requirement the release signs the speech helper with.
// macOS keeps the Speech answer for any build that meets it, so a new build keeps the answer.
const speechRequirement = `designated => identifier "dev.walkie.transcribe"`

// compileSpeechHelper compiles the speech helper with swiftc only, into a temp folder. Its
// signature is the linker's own, which is what the release had before it signed the helper.
func compileSpeechHelper(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("swiftc"); err != nil {
		t.Skip("swiftc is not installed")
	}
	out := filepath.Join(t.TempDir(), "walkie-transcribe")
	cmd := exec.Command("swiftc", "-O", "../../helpers/walkie-transcribe.swift", "-o", out,
		"-Xlinker", "-sectcreate", "-Xlinker", "__TEXT", "-Xlinker", "__info_plist",
		"-Xlinker", "../../helpers/walkie-transcribe-Info.plist")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("swiftc: %v\n%s", err, b)
	}
	return out
}

// buildSpeechHelper builds the speech helper the way release/build.sh does: compiled, then
// signed by the same script. So the test checks the same binary a release ships.
func buildSpeechHelper(t *testing.T) string {
	t.Helper()
	out := compileSpeechHelper(t)
	if msg, code := runSignScript(t, out); code != 0 {
		t.Fatalf("sign-speech-helper.sh exit %d: %s", code, msg)
	}
	return out
}

// runSignScript runs helpers/sign-speech-helper.sh with the given arguments.
func runSignScript(t *testing.T, args ...string) (string, int) {
	t.Helper()
	if _, err := exec.LookPath("codesign"); err != nil {
		t.Skip("codesign is not installed")
	}
	cmd := exec.Command("/bin/sh", append([]string{"../../helpers/sign-speech-helper.sh"}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run sign script: %v", err)
	}
	return stderr.String(), code
}

// TestSpeechHelperHasAFixedIdentity checks that the shipped helper carries a fixed identifier
// and a requirement that names only it, and that the check refuses anything else. A helper
// signed by its code hash loses the Speech answer on every update.
func TestSpeechHelperHasAFixedIdentity(t *testing.T) {
	helper := buildSpeechHelper(t)
	var info bytes.Buffer
	cmd := exec.Command("codesign", "-dv", helper)
	cmd.Stderr = &info
	if err := cmd.Run(); err != nil {
		t.Fatalf("codesign -dv: %v\n%s", err, info.String())
	}
	if !strings.Contains("\n"+info.String(), "\nIdentifier=dev.walkie.transcribe\n") {
		t.Errorf("identifier is not dev.walkie.transcribe:\n%s", info.String())
	}
	req, err := exec.Command("codesign", "-d", "-r-", helper).Output()
	if err != nil {
		t.Fatalf("codesign -d -r-: %v", err)
	}
	if got := strings.TrimSpace(string(req)); got != speechRequirement {
		t.Errorf("requirement = %q, want %q", got, speechRequirement)
	}
	if msg, code := runSignScript(t, "--check", helper); code != 0 {
		t.Errorf("--check on the signed helper: exit %d: %s", code, msg)
	}

	notMachO := filepath.Join(t.TempDir(), "walkie-transcribe")
	if err := os.WriteFile(notMachO, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	refused := map[string][]string{
		"the linker's own signature": {"--check", compileSpeechHelper(t)},
		"a missing file":             {filepath.Join(t.TempDir(), "gone")},
		"a missing file, check only": {"--check", filepath.Join(t.TempDir(), "gone")},
		"a file that is not Mach-O":  {notMachO},
		"no path":                    {},
	}
	for name, args := range refused {
		stderr, code := runSignScript(t, args...)
		if code != 1 || strings.TrimSpace(stderr) == "" {
			t.Errorf("%s: exit %d, stderr %q; want exit 1 with a reason", name, code, stderr)
		}
	}
}

// runHelper runs the built helper with no marker in its environment, the way walkie does.
func runHelper(t *testing.T, helper string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(helper, args...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "WALKIE_TRANSCRIBE_DISCLAIMED=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
		// A process killed by a signal has no exit code; report it the way a shell does.
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			code = 128 + int(ws.Signal())
		}
	} else if err != nil {
		t.Fatalf("run %v: %v", args, err)
	}
	return stdout.String(), stderr.String(), code
}

// TestSpeechHelperRunsAsItsOwnProcess checks that the helper restarts itself as its own
// responsible process and carries its Speech usage text, so macOS asks instead of killing it.
// It never asks for the permission itself.
func TestSpeechHelperRunsAsItsOwnProcess(t *testing.T) {
	helper := buildSpeechHelper(t)
	data, err := os.ReadFile(helper)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("NSSpeechRecognitionUsageDescription")) {
		t.Fatal("the helper carries no Speech usage text")
	}
	if out, _, code := runHelper(t, helper, "--self-check"); code != 0 || strings.TrimSpace(out) != "disclaimed" {
		t.Fatalf("--self-check gave %q exit %d, want disclaimed exit 0", out, code)
	}
	out, _, code := runHelper(t, helper, "--authorization-status")
	switch strings.TrimSpace(out) {
	case "authorized", "denied", "restricted", "not-determined", "unknown":
	default:
		t.Fatalf("--authorization-status printed %q", out)
	}
	if code != 0 {
		t.Fatalf("--authorization-status exit %d", code)
	}
	// A missing audio file is refused before the helper asks for any permission.
	missing := filepath.Join(t.TempDir(), "missing.wav")
	if _, errOut, code := runHelper(t, helper, missing); code != 1 || strings.TrimSpace(errOut) == "" {
		t.Fatalf("a missing audio file gave exit %d and stderr %q, want exit 1 with a reason", code, errOut)
	}
}

// TestSpeechHelperChildEndsWithParent checks that the restarted child stops when its parent is
// killed, because walkie stops the helper with SIGKILL and that signal cannot be passed on.
func TestSpeechHelperChildEndsWithParent(t *testing.T) {
	helper := buildSpeechHelper(t)
	cmd := exec.Command(helper, "--self-check-hold")
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "WALKIE_TRANSCRIBE_DISCLAIMED=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		cmd.Process.Kill()
		t.Fatalf("no child pid: %v", err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || child <= 0 || child == cmd.Process.Pid {
		cmd.Process.Kill()
		t.Fatalf("child pid line %q", line)
	}
	// Only kill what this test started, even when it fails.
	t.Cleanup(func() { syscall.Kill(child, syscall.SIGKILL) })
	cmd.Process.Kill()
	cmd.Wait()
	deadline := time.Now().Add(2 * time.Second)
	for syscall.Kill(child, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("child %d still runs 2 s after its parent was killed", child)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
