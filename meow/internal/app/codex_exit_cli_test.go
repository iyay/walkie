package app

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/lifecycle"
	"walkie/internal/ownership"
)

// Existing launch fixtures model unknown/older CLIs; capability tests opt in explicitly.
func init() { launcher.CodexNoDaemonSupport = func(string) bool { return false } }

func TestCodexCLIExitAdmissionAndStatus(t *testing.T) {
	s, _, r := exitFlowRig(t)
	t.Setenv("CODEX_THREAD_ID", "thread-1")
	t.Setenv("WALKIE_HARNESS", "Codex")
	oldTree := lifecycle.ExitTree
	lifecycle.ExitTree = ownership.Tree
	t.Cleanup(func() { lifecycle.ExitTree = oldTree })
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	oldWait := s.codexExit.wait
	s.codexExit.wait = func(ctx context.Context, d time.Duration) error {
		once.Do(func() { close(entered) })
		select {
		case <-release:
			return oldWait(ctx, d)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	code, out, errOut := runTestCLI(t, r.dir, "exit", "1")
	if code != 0 || !strings.Contains(out, "pending") || !strings.Contains(out, "--status") {
		t.Fatalf("exit %d %q %q", code, out, errOut)
	}
	id := regexp.MustCompile(`[0-9a-f]{32}`).FindString(out)
	if id == "" {
		t.Fatal("no operation id")
	}
	<-entered
	if code, _, _ := runTestCLI(t, r.dir, "exit", "--status", id); code != 2 {
		t.Fatalf("pending status code %d", code)
	}
	if !newCLI(r.dir).SessionExists(1) {
		t.Fatal("pending response claimed cleanup")
	}
	r.marker = id
	r.autoExit = true
	r.screen = strings.ReplaceAll(exitScreens["idle"], exitTestID, id)
	body, _ := os.ReadFile(r.rollout)
	os.WriteFile(r.rollout, []byte(strings.ReplaceAll(string(body), exitTestID, id)), 0600)
	done := s.codexExit.start(id)
	close(release)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("CLI exit did not complete")
	}
	code, out, errOut = runTestCLI(t, r.dir, "exit", "--status", id)
	if code != 0 || !strings.Contains(out, "completed") || !strings.Contains(out, "codex resume thread-1") {
		t.Fatalf("completed %d %q %q", code, out, errOut)
	}
}

func TestCodexCLIExitRefusalKeepsSession(t *testing.T) {
	s, wa, r := exitFlowRig(t)
	t.Setenv("CODEX_THREAD_ID", "thread-1")
	t.Setenv("WALKIE_HARNESS", "Codex")
	oldTree := lifecycle.ExitTree
	lifecycle.ExitTree = ownership.Tree
	t.Cleanup(func() { lifecycle.ExitTree = oldTree })
	p := r.procs[r.owner.Pid]
	p.command = "codex app-server"
	r.procs[r.owner.Pid] = p
	code, out, errOut := runTestCLI(t, r.dir, "exit", "1")
	if code != 1 || !strings.Contains(out+errOut, "--no-daemon") || !newCLI(r.dir).SessionExists(1) || len(wa.left) > 0 {
		t.Fatalf("refusal %d %q %q left %v", code, out, errOut, wa.left)
	}
	op, err := s.codexExit.store.all()
	if err != nil || len(op) > 0 {
		t.Fatalf("refused request retained operations %v %v", op, err)
	}
}

func TestCodexCLIExitStatusFailures(t *testing.T) {
	s, _, r := exitFlowRig(t)
	op := exitFlowAdmit(t, s, r)
	s.codexExit.store.move(op.ID, "pending", "failed", "session kept")
	if code, out, _ := runTestCLI(t, r.dir, "exit", "--status", op.ID); code != 1 || !strings.Contains(out, "session kept") {
		t.Fatalf("failed status %d %q", code, out)
	}
	if code, _, _ := runTestCLI(t, r.dir, "exit", "--status", "../escape"); code != 1 {
		t.Fatalf("bad id code %d", code)
	}
}

func TestCodexCLIExitKeepsNativeAppBehavior(t *testing.T) {
	r := newCodexExitRig(t, "t-app")
	if err := harnessrt.SaveSessionNativeApp(filepath.Join(r.dir, "sessions", "1"), harnessrt.NativeApp{BundleID: "com.openai.chat", Path: "/Applications/ChatGPT.app"}); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runTestCLI(t, r.dir, "exit", "1")
	if code != 1 || len(parkedIDs(t, r.dir)) != 1 || len(*r.killed) != 0 || !strings.Contains(out, "Codex keeps running") {
		t.Fatalf("native behavior changed: %d %q parked %v", code, out, parkedIDs(t, r.dir))
	}
}
