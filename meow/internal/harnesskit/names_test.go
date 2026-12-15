package harnesskit

import "testing"

func TestCloseAndGuardResumeCommands(t *testing.T) {
	for _, c := range []struct{ program, id, want string }{
		{"claude", "c-1", "claude --resume c-1"},
		{"codex", "t-1", "codex resume t-1"},
		{"omp", "p-1", "omp --resume=p-1"},
		{"pi", "p-2", "pi --session p-2"},
		{"opencode", "ses_1", "opencode --session ses_1"},
		{"claude", "", "claude"},
		{"codex", "", "codex"},
	} {
		if got := ResumeFor(c.program, c.id); got != c.want {
			t.Fatalf("%s %q: %q, want %q", c.program, c.id, got, c.want)
		}
	}
	// A harness that is not ours keeps its bare name, never a guessed flag.
	if got := ResumeFor("nope", "x"); got != "nope" {
		t.Fatalf("unknown harness: %q", got)
	}
}
