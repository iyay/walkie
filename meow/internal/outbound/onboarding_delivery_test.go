package outbound

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/delivery"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

func TestOnboardingCaps(t *testing.T) {
	const ws = "ws_0a1b2c3d4e5f6a7b"
	write := func(t *testing.T, path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	inWorkspace := func(removing bool) func(*testing.T, string, string) {
		return func(t *testing.T, dir, _ string) {
			write(t, filepath.Join(statedir.SessionDir(dir, 1), "workspace"), ws)
			w := workspaces.Workspace{ID: ws, Root: dir, Name: "project", Dispatcher: statedir.NoDispatcher, Removing: removing}
			if err := workspaces.SaveIn(dir, w); err != nil {
				t.Fatal(err)
			}
		}
	}
	harness := func(name string) func(*testing.T, string, string) {
		return func(t *testing.T, dir, home string) {
			write(t, filepath.Join(statedir.SessionDir(dir, 1), "harness"), name)
			write(t, filepath.Join(home, ".claude", "settings.json"), `{"hooks":{"SessionStart":[{"matcher":"resume|clear","hooks":[{"command":"~/.claude/hooks/walkie-resume-hint.sh"}]}]}}`)
		}
	}
	usedVoice := func(t *testing.T, dir, _ string) { delivery.NoteOnboardingUse(dir, "user", "voice") }
	cases := []struct {
		name, account, feature string
		setup                  func(t *testing.T, dir, home string)
		want                   delivery.OnboardingContext
	}{
		{name: "empty account and no state", want: delivery.OnboardingContext{}},
		{name: "account with no onboarding file", account: "user", want: delivery.OnboardingContext{}},
		{name: "account with a file", account: "user", setup: usedVoice, want: delivery.OnboardingContext{Used: map[string]bool{"voice": true}}},
		{name: "empty account skips the file", setup: usedVoice, want: delivery.OnboardingContext{}},
		{name: "session in a workspace with no dispatcher", setup: inWorkspace(false), want: delivery.OnboardingContext{ByProject: true, NoDispatcher: true}},
		{name: "session in a workspace being removed", setup: inWorkspace(true), want: delivery.OnboardingContext{}},
		{name: "harness in the table", setup: harness("Claude Code"), want: delivery.OnboardingContext{Fresh: true}},
		{name: "harness not in the table", setup: harness("Codex"), want: delivery.OnboardingContext{}},
		{name: "feedback store with a config", setup: func(t *testing.T, dir, _ string) {
			if err := report.NewFeedbackStore(dir).Configure(context.Background(), "https://collector.example.workers.dev/", "test-only-feedback-token-not-a-secret"); err != nil {
				t.Fatal(err)
			}
		}, want: delivery.OnboardingContext{Feedback: true}},
		{name: "voice with a transcriber set", feature: "voice", setup: func(t *testing.T, dir, _ string) {
			write(t, filepath.Join(dir, "transcriber"), "whisper")
		}, want: delivery.OnboardingContext{Voice: true}},
		{name: "transcriber set but no voice asked", setup: func(t *testing.T, dir, _ string) {
			write(t, filepath.Join(dir, "transcriber"), "whisper")
		}, want: delivery.OnboardingContext{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir, home := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			if err := os.MkdirAll(statedir.SessionDir(dir, 1), 0o700); err != nil {
				t.Fatal(err)
			}
			if c.setup != nil {
				c.setup(t, dir, home)
			}
			got := OnboardingCaps(dir, c.account, 1, c.feature)
			if c.want.Used == nil {
				c.want.Used = map[string]bool{}
			}
			if got.Feedback != c.want.Feedback || got.Voice != c.want.Voice || got.ByProject != c.want.ByProject ||
				got.NoDispatcher != c.want.NoDispatcher || got.Peer != c.want.Peer || got.Fresh != c.want.Fresh ||
				len(got.Used) != len(c.want.Used) || got.Used["voice"] != c.want.Used["voice"] {
				t.Fatalf("caps = %+v, want %+v", got, c.want)
			}
		})
	}
}
