package launcher

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"walkie/internal/platform"
	"walkie/internal/terminals"
)

// A launchd daemon has a short PATH, so a program the user installed in their own folders is found
// through the login PATH walkie saved.
func TestOpencodeProgramUsesTheLoginPath(t *testing.T) {
	bin := t.TempDir()
	program := filepath.Join(bin, "opencode")
	if err := os.WriteFile(program, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := opencodeProgram(bin + ":/usr/bin"); got != program {
		t.Fatalf("program %q, want %q", got, program)
	}
	// A login PATH without it falls back to the PATH this process has.
	before := platform.LookProgram
	platform.LookProgram = func(name string) (string, error) { return "/stub/" + name, nil }
	t.Cleanup(func() { platform.LookProgram = before })
	if got := opencodeProgram("/nowhere"); got != "/stub/opencode" {
		t.Fatalf("fallback %q", got)
	}
}

// A child of opencode can keep the output pipes open after opencode dies. The call must still end
// soon after its context, or the launch lock is held for as long as that child lives.
func TestOpencodeAPIEndsWhenAGrandchildHoldsThePipes(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nsleep 8 &\nwait\n"
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	if err := os.WriteFile(LoginPath(state), []byte(bin+":/bin:/usr/bin"), 0o600); err != nil {
		t.Fatal(err)
	}
	if LoadLoginPath(state) == "" {
		t.Fatal("the test saved no login PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := runOpencodeAPI(ctx, state, t.TempDir(), []string{"GET", "/api/x"}, 100*time.Millisecond); err == nil {
		t.Fatal("the call reported success")
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the call took %s after a 100ms context", took)
	}
}

func TestTheCommandStepHasItsDeadline(t *testing.T) {
	var left time.Duration
	before := OpencodeAPI
	OpencodeAPI = func(ctx context.Context, _, _ string, _ []string) (string, error) {
		if deadline, ok := ctx.Deadline(); ok {
			left = time.Until(deadline)
		}
		return "{}", nil
	}
	t.Cleanup(func() { OpencodeAPI = before })
	SendOpencodeLaunch(t.TempDir(), "ses_a", terminals.LaunchSpec{Dir: "/tmp/project", Env: map[string]string{}}, nil)
	OpencodeSends.Wait()
	if left < time.Minute || left > opencodeCommandTimeout {
		t.Fatalf("%s left of %s", left, opencodeCommandTimeout)
	}
}

// opencode can answer in full and leave a helper holding the pipes. The answer still counts.
func TestOpencodeAPIKeepsACompleteAnswer(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf answer\nsleep 5 &\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	if err := os.WriteFile(LoginPath(state), []byte(bin+":/bin:/usr/bin"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runOpencodeAPI(context.Background(), state, t.TempDir(), []string{"GET", "/api/x"}, 100*time.Millisecond)
	if err != nil || out != "answer" {
		t.Fatalf("got %q, %v", out, err)
	}
}
