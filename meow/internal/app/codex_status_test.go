package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

const statusThread = "019abcde-12a4-7b00-8c00-0000a00b0001"

func codexIdleScreen() string {
	return "›\x1b[2m Ask Codex to do anything\x1b[0m\n  GPT-6.1-Sol medium · /tmp/project\n"
}

func nativeCodexStatus(id string) string {
	return "/status\n  >_ OpenAI Codex (v0.167.1)\n  Model: GPT-6.1-Sol\n  Directory: /tmp/project\n  Permissions: Read Only (never)\n  Session: \x1b[22m" + id + "\x1b[0m\n  Token usage: 0 total (0 input + 0 output)\n  Limits: data not available yet\n" + codexIdleScreen()
}

func codexStatusFixture(t *testing.T) (*newCatch, string) {
	t.Helper()
	nc := newCatchFixture(t)
	d := filepath.Join(nc.dir, "sessions", "1")
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{9800002: {ppid: 9800003, command: "codex --no-daemon", start: lstart(at)}, 9800003: {ppid: 1, command: "-zsh", start: lstart(at)}})
	home := t.TempDir()
	for name, value := range map[string]string{"harness": "Codex", "codex-home": home, "model": "GPT-6.1-Sol · medium"} {
		if err := statedir.WriteFile(filepath.Join(d, name), value+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	return nc, d
}

func TestCodexStatusReadsOwnedFreshNativeResponse(t *testing.T) {
	nc, d := codexStatusFixture(t)
	nc.screen = codexIdleScreen()
	original := terminals.RealTermRun
	terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
		out, err := original(ctx, argv, dir)
		if len(argv) > 2 && argv[len(argv)-1] == "Enter" {
			nc.screen = nativeCodexStatus(statusThread)
		}
		return out, err
	}
	defer func() { terminals.RealTermRun = original }()
	c := newCLI(nc.dir)
	target, err := harnessrt.CodexStatusTargetFor(&c.Env, context.Background(), 1, terminals.RealTermRun)
	if err != nil {
		t.Fatal(err)
	}
	id, err := target.Query(context.Background(), terminals.RealTermRun)
	if err != nil || id != statusThread {
		t.Fatalf("status destination %q %v", id, err)
	}
	if len(nc.typed) != 2 || nc.typed[0][len(nc.typed[0])-1] != "/status" {
		t.Fatalf("query typed: %v", nc.typed)
	}
	if got := statedir.SessionFile(d, "harness-id"); strings.TrimSpace(got) != "old" {
		t.Fatalf("query rebound session: %q", got)
	}
}

func TestCodexStatusHandlesWrappedNativeSessionField(t *testing.T) {
	nc, _ := codexStatusFixture(t)
	nc.screen = codexIdleScreen()
	original := terminals.RealTermRun
	terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
		out, err := original(ctx, argv, dir)
		if argv[len(argv)-1] == "Enter" {
			nc.screen = strings.Replace(nativeCodexStatus(statusThread), statusThread, statusThread[:23]+"\n                      "+statusThread[23:], 1)
		}
		return out, err
	}
	defer func() { terminals.RealTermRun = original }()
	target, err := harnessrt.CodexStatusTargetFor(&clienv.Env{Dir: nc.dir}, context.Background(), 1, terminals.RealTermRun)
	if err != nil {
		t.Fatal(err)
	}
	id, err := target.Query(context.Background(), terminals.RealTermRun)
	if err != nil || id != statusThread {
		t.Fatalf("wrapped status: %q %v", id, err)
	}
}

func TestCodexStatusRejectsUnprovedResponses(t *testing.T) {
	for _, tc := range []struct{ name, output string }{
		{"empty", ""},
		{"printed uuid", codexIdleScreen() + "\n" + statusThread},
		{"no session", strings.ReplaceAll(nativeCodexStatus(statusThread), "Session:", "Reference:")},
		{"multiple sessions", strings.ReplaceAll(nativeCodexStatus(statusThread), "  Token usage:", "  Session: 019abcde-12a4-7b00-8c00-0000a00b0002\n  Token usage:")},
		{"malformed id", nativeCodexStatus("../../thread")},
		{"truncated", strings.ReplaceAll(nativeCodexStatus(statusThread), "  Limits: data not available yet\n", "")},
		{"stale idle", codexIdleScreen()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nc, d := codexStatusFixture(t)
			nc.screen = codexIdleScreen()
			original := terminals.RealTermRun
			terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
				out, err := original(ctx, argv, dir)
				if argv[len(argv)-1] == "Enter" {
					nc.screen = tc.output
				}
				return out, err
			}
			defer func() { terminals.RealTermRun = original }()
			target, err := harnessrt.CodexStatusTargetFor(&clienv.Env{Dir: nc.dir}, context.Background(), 1, terminals.RealTermRun)
			if err != nil {
				t.Fatal(err)
			}
			id, err := target.Query(context.Background(), terminals.RealTermRun)
			if err == nil || id != "" {
				t.Fatalf("unproved response accepted: %q %v", id, err)
			}
			if strings.TrimSpace(statedir.SessionFile(d, "harness-id")) != "old" {
				t.Fatal("failed query changed binding")
			}
		})
	}
}

func TestCodexStatusNeverTypesIntoBusyDraftOrDialog(t *testing.T) {
	for name, vt := range map[string]string{
		"draft":           strings.ReplaceAll(codexIdleScreen(), "›\x1b[2m Ask Codex to do anything", "›unsent draft\x1b[2m"),
		"multiline draft": "›\n  draft second line\n  GPT-6.1-Sol medium · /tmp/project\n",
		"busy":            "Working (1s • esc to interrupt)\n" + codexIdleScreen(),
		"dialog":          "Select model\n› 1. Yes\n  GPT-6.1-Sol medium · /tmp/project\n",
	} {
		t.Run(name, func(t *testing.T) {
			nc, _ := codexStatusFixture(t)
			nc.screen = vt
			target, err := harnessrt.CodexStatusTargetFor(&clienv.Env{Dir: nc.dir}, context.Background(), 1, terminals.RealTermRun)
			if err != nil {
				t.Fatal(err)
			}
			id, err := target.Query(context.Background(), terminals.RealTermRun)
			if err == nil || id != "" || len(nc.typed) != 0 {
				t.Fatalf("unsafe query: %q %v %v", id, err, nc.typed)
			}
		})
	}
}

func TestCodexStatusRechecksOwnerBeforeEnter(t *testing.T) {
	for _, field := range []string{"codex-home", "pane", "harness-pid"} {
		t.Run(field, func(t *testing.T) {
			nc, d := codexStatusFixture(t)
			nc.screen = codexIdleScreen()
			original := terminals.RealTermRun
			terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
				out, err := original(ctx, argv, dir)
				if argv[len(argv)-1] == "/status" {
					value := map[string]string{"codex-home": t.TempDir(), "pane": `{"backend":"tmux","pane":"%6"}`, "harness-pid": `{"pid":9800002,"start":1}`}[field]
					if err := statedir.WriteFile(filepath.Join(d, field), value+"\n"); err != nil {
						t.Fatal(err)
					}
				}
				return out, err
			}
			defer func() { terminals.RealTermRun = original }()
			target, err := harnessrt.CodexStatusTargetFor(&clienv.Env{Dir: nc.dir}, context.Background(), 1, terminals.RealTermRun)
			if err != nil {
				t.Fatal(err)
			}
			id, err := target.Query(context.Background(), terminals.RealTermRun)
			if err == nil || id != "" || len(nc.typed) != 1 {
				t.Fatalf("changed owner took Enter: %q %v %v", id, err, nc.typed)
			}
		})
	}
}

func TestCodexStatusStaleCompleteFrameIsNotProof(t *testing.T) {
	nc, _ := codexStatusFixture(t)
	nc.screen = nativeCodexStatus(statusThread)
	target, err := harnessrt.CodexStatusTargetFor(&clienv.Env{Dir: nc.dir}, context.Background(), 1, terminals.RealTermRun)
	if err != nil {
		t.Fatal(err)
	}
	id, err := target.Query(context.Background(), terminals.RealTermRun)
	if err == nil || id != "" {
		t.Fatalf("stale frame accepted: %q %v", id, err)
	}
}

func TestCodexStatusTransportFailuresAndForeignClientsRefuse(t *testing.T) {
	for _, which := range []string{"capture", "typing", "foreign client"} {
		t.Run(which, func(t *testing.T) {
			nc, _ := codexStatusFixture(t)
			nc.screen = codexIdleScreen()
			original := terminals.RealTermRun
			terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
				if which == "capture" && strings.Contains(strings.Join(argv, " "), "capture-pane") {
					return "", errors.New("capture failed")
				}
				return original(ctx, argv, dir)
			}
			defer func() { terminals.RealTermRun = original }()
			if which == "typing" {
				nc.fail = errors.New("typing failed")
			}
			if which == "foreign client" {
				at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
				useFakeProcs(t, map[int]fakeProc{9800002: {ppid: 9800003, command: "codex app-server", start: lstart(at)}, 9800003: {ppid: 1, command: "-zsh", start: lstart(at)}})
			}
			target, err := harnessrt.CodexStatusTargetFor(&clienv.Env{Dir: nc.dir}, context.Background(), 1, terminals.RealTermRun)
			if err == nil {
				_, err = target.Query(context.Background(), terminals.RealTermRun)
			}
			if err == nil {
				t.Fatal("unsafe query succeeded")
			}
			if which != "typing" && len(nc.typed) != 0 {
				t.Fatalf("typed after refusal: %v", nc.typed)
			}
		})
	}
}

func TestCodexStatusFooterChangesCannotRefreshAnOldStatusFrame(t *testing.T) {
	nc, _ := codexStatusFixture(t)
	nc.screen = nativeCodexStatus(statusThread)
	original := terminals.RealTermRun
	terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
		out, err := original(ctx, argv, dir)
		if argv[len(argv)-1] == "Enter" {
			nc.screen = strings.ReplaceAll(nc.screen, "GPT-6.1-Sol medium ·", "GPT-6.1-Sol high ·")
		}
		return out, err
	}
	target, err := harnessrt.CodexStatusTargetFor(&clienv.Env{Dir: nc.dir}, context.Background(), 1, terminals.RealTermRun)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := target.Query(context.Background(), terminals.RealTermRun); err == nil || id != "" {
		t.Fatalf("footer refreshed stale frame: %q %v", id, err)
	}
}
