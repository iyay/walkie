package cmdline

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/installer"
	"walkie/internal/report"
	"walkie/internal/upkeep"
	"walkie/internal/wiring/wiringtest"
)

// wizardHarness is a home with the folders of two harnesses, and a wizard whose writes are
// recorded instead of performed.
type wizardHarness struct {
	home    string
	wizard  *installer.Wizard
	written []string
	paired  string
	phone   string
	// removed is what the recorded integration step reports it took out.
	removed []string
	// noted is each text the own-chat note seam took; noteFail, when set, picks the
	// texts it refuses.
	noted    []string
	noteFail func(text string) bool
}

func newWizardHarness(t *testing.T, answers string) *wizardHarness {
	t.Helper()
	// A Mac test that says yes to the lid must never reach real sudo or visudo. Tests that
	// check the lid set their own stub on top of this one.
	oldLid := upkeep.LidCommand
	upkeep.LidCommand = func(name string, _ ...string) error { return errors.New(name + " never runs in a test") }
	t.Cleanup(func() { upkeep.LidCommand = oldLid })
	home := t.TempDir()
	for _, rel := range []string{".claude", ".config/opencode"} {
		if err := os.MkdirAll(filepath.Join(home, rel), 0700); err != nil {
			t.Fatal(err)
		}
	}
	// Claude Code is wired already, so these tests get no hook question at the Review.
	wiringtest.WriteSettings(t, home, ".claude/settings.json", claudeWired)
	// The state folder a cli resolves in this home when nothing else is set.
	rec := &wizardH{home: home, in: strings.NewReader(answers), out: io.Discard, dir: filepath.Join(home, ".local", "state", "walkie")}
	return rec.wizard()
}

// wizardH builds a wizard over a scripted reader with recording seams.
type wizardH struct {
	home string
	in   io.Reader
	out  io.Writer
	// dir is the state folder the cli resolved; empty in tests that do not care.
	dir string
}

func (h *wizardH) wizard() *wizardHarness {
	w := NewWizard(&CLI{Env: clienv.Env{Dir: h.dir, In: h.in, Out: h.out}})
	w.Home = h.home
	rec := &wizardHarness{home: h.home, wizard: w}
	w.InstallPackage = func(bundle, home, version string) error {
		rec.written = append(rec.written, "package "+version)
		if err := os.MkdirAll(filepath.Join(home, ".local", "share", "walkie", "versions", version), 0700); err != nil {
			return err
		}
		return os.MkdirAll(filepath.Join(home, ".local", "bin"), 0700)
	}
	w.ApplyIntegrations = func(home string, selected []string) ([]string, []string, error) {
		rec.written = append(rec.written, "integrations "+strings.Join(selected, ","))
		return selected, rec.removed, nil
	}
	// No network in a test: the pinned release is a local bundle.
	w.FetchRelease = func(context.Context) (string, string, error) {
		rec.written = append(rec.written, "release 1.0.0")
		return "walkie_1.0.0_bundle.tar.gz", "1.0.0", nil
	}
	w.ApplySleep = func(enable bool) error {
		if enable {
			rec.written = append(rec.written, "sleep on")
		}
		return nil
	}
	// Tests run as Linux unless they say otherwise, so the macOS-only lid question does not
	// shift the scripted answers of tests that are not about the lid.
	w.LidSupported = func() bool { return false }
	// No test depends on the real ffmpeg or platform for the voice line.
	w.VoiceNative = func() bool { return false }
	w.VoiceFFmpeg = func() bool { return false }
	w.SpeechAuth = func(string) (string, error) { return "", errors.New("no speech helper in tests") }
	// No test sees a real login service unless it says so.
	w.LoginActive = func() bool { return false }
	// tmux is found and nothing really installs it: a test never runs a package manager.
	w.HasTmux = func() bool { return true }
	// Only tmux is on this computer unless a test says otherwise, so no run depends on the
	// real PATH.
	w.HasProgram = func(name string) bool { return name == "tmux" }
	w.RunPackage = func(argv []string) error {
		rec.written = append(rec.written, "run "+strings.Join(argv, " "))
		return nil
	}
	w.StartPairing = func(_ context.Context, choice, phone string) (installer.PairResult, error) {
		rec.paired = choice
		rec.phone = phone
		return installer.PairResult{}, nil
	}
	// The wait for the WhatsApp link never asks a real daemon or waits real time in a test.
	w.LinkedCheck = func() bool { return false }
	w.MakeCommunity = func(context.Context) error { return nil }
	w.NewCode = func(context.Context, string, string) (installer.PairResult, error) {
		return installer.PairResult{}, nil
	}
	w.CodeLife = func() time.Duration { return time.Hour }
	w.LinkTick = time.Millisecond
	// No test sends to a real WhatsApp: the Announcement send is recorded.
	w.SendNote = func(text string) bool {
		if rec.noteFail != nil && rec.noteFail(text) {
			return false
		}
		rec.noted = append(rec.noted, text)
		return true
	}
	return rec
}

// claudeWired lists all seven Claude Code hooks.
const claudeWired = `{"hooks": {
  "PreToolUse": [{"matcher": "AskUserQuestion", "hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-ask-guard.sh"}]},
                 {"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-watch-guard.sh"}]},
                 {"matcher": "Skill", "hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-skill-seen.sh"}]}],
  "Stop": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-watch-guard.sh"}]}],
  "SessionStart": [{"matcher": "resume", "hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-resume-hint.sh"}]}],
  "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-channel-hint.sh"}]}],
  "PermissionRequest": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-permission-guard.sh", "timeout": 660}]}],
  "StopFailure": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-harness-event.sh"}]}]
}}`

// noPushEnv drops the push settings a developer's shell may carry, so a test only sees the
// state folder it made.
func noPushEnv(t *testing.T) {
	t.Helper()
	t.Setenv("WALKIE_NTFY_URL", "")
	t.Setenv("WALKIE_NTFY_TOKEN", "")
}

const feedbackTestToken = "test-only-feedback-token-not-a-secret"

func feedbackTestOrigin() report.FeedbackOrigin {
	return report.FeedbackOrigin{Account: "local-account", Chat: "120363000000000001@g.us", Session: 1, Binding: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
}

const feedbackTestEndpoint = "https://collector.example.workers.dev/"
