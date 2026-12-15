package cmdline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/platform"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// After a restart walkie can still hold a session's records while its harness is gone.
// Recovery opens that harness again on the exact conversation it had. It never starts a new
// conversation: an id, a history, a folder or a program it cannot prove stops it with a reason.

// RecoveryHarnessSpec is the launch that reopens session n's own conversation: its harness on
// its saved PATH, in its saved folder, with the managed launch's no-permission flag and the claim
// the reopened harness must show back. It checks the claim, the id, the folder, the program and
// the history first, since any of them missing would start a fresh conversation instead.
func RecoveryHarnessSpec(ctx context.Context, state string, n int, claim resumeall.RecoveryClaim) (terminals.LaunchSpec, error) {
	c := &CLI{Env: clienv.Env{Dir: state}}
	d := c.SessionDir(n)
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	id := strings.TrimSpace(statedir.SessionFile(d, "harness-id"))
	if claim.Session != n || claim.Harness != harness || claim.HarnessID != id || !resumeall.RecoveryToken.MatchString(claim.Token) {
		return terminals.LaunchSpec{}, fmt.Errorf("session #%d: the recovery claim does not match its saved conversation", n)
	}
	resume, ok := harnesskit.RecoveryResume[harness]
	if !ok {
		return terminals.LaunchSpec{}, fmt.Errorf("session #%d: walkie cannot resume a %q conversation exactly", n, harness)
	}
	// The id goes into argv, a file pattern and an API path, so only its known shape passes.
	if !resume.ID.MatchString(id) {
		return terminals.LaunchSpec{}, fmt.Errorf("session #%d has no usable conversation id", n)
	}
	// A dispatcher with no saved folder falls back to its workspace root, as resume all checked.
	w, _ := workspaces.LoadIn(state, strings.TrimSpace(statedir.SessionFile(d, workspaces.File)))
	dir := resumeall.SessionStartDir(d, w)
	if st, err := os.Stat(dir); !filepath.IsAbs(dir) || err != nil || !st.IsDir() {
		return terminals.LaunchSpec{}, fmt.Errorf("session #%d: its saved folder %q is missing", n, dir)
	}
	path := strings.TrimSpace(statedir.SessionFile(d, "path"))
	if path == "" {
		path = launcher.LoadLoginPath(state)
	}
	program := launcher.BuiltInLaunch[harness][0]
	exe, ok := platform.FindOnPath(program, path)
	if !ok {
		return terminals.LaunchSpec{}, fmt.Errorf("session #%d: %s not found on the session's PATH", n, program)
	}
	env := map[string]string{"WALKIE_HARNESS": harness, launcher.RecoveryEnv: claim.EnvValue(), "PATH": path}
	codexHome := ""
	if harness == "Codex" {
		// The home comes from the session, never from this shell, which may be another account.
		b, ok := harnessrt.CodexBindingFor(&c.Env, n)
		if !ok {
			return terminals.LaunchSpec{}, fmt.Errorf("session #%d has no Codex home on record", n)
		}
		codexHome = b.Home
		env["CODEX_HOME"] = codexHome
	}
	if err := recoveryHistory(ctx, state, harness, id, dir, codexHome); err != nil {
		return terminals.LaunchSpec{}, fmt.Errorf("session #%d: %w", n, err)
	}
	argv := []string{exe}
	if flag, ok := launcher.NoPermissionFlag[harness]; ok {
		argv = append(argv, flag.Flags[0])
	}
	argv = append(argv, resume.Args(id)...)
	// Claude Code reads the resume hint only at its next turn, and a reopened conversation has
	// none, so the prompt gives it that turn and it starts its own watcher at once.
	if harness == "Claude Code" {
		argv = append(argv, fmt.Sprintf("/walkie resume %d", n))
	}
	// The word is known before the launch, so the new tab carries it from the start.
	label := strings.TrimSpace(statedir.SessionFile(d, "name"))
	if label == "" {
		label = fmt.Sprintf("%s #%d", harness, n)
	}
	return terminals.LaunchSpec{
		Dir:   dir,
		Argv:  recoveryCLIArgv(harness, argv, path),
		Label: label,
		Env:   env,
	}, nil
}

// recoveryHistory proves the harness still has the conversation. A harness that is told to
// open an id it does not have may start an empty one under that id, which would look like a
// recovery and lose the work.
func recoveryHistory(ctx context.Context, state, harness, id, dir, codexHome string) error {
	if harness == "OpenCode" {
		return opencodeHistory(ctx, state, dir, id)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if found, _ := filepath.Glob(harnesskit.HistoryPattern(home, harness, id, codexHome)); len(found) > 0 {
		return nil
	}
	return fmt.Errorf("no %s history for conversation %s", harness, id)
}

// opencodeHistory asks OpenCode's own service for the session. It only reads: the create call
// a fresh launch uses would make a new session.
func opencodeHistory(ctx context.Context, state, dir, id string) error {
	out, err := launcher.OpencodeAPI(ctx, state, dir, []string{"GET", "/api/session/" + id})
	if err != nil {
		return fmt.Errorf("no OpenCode history for session %s: %v", id, err)
	}
	var got struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(out), &got) != nil || got.Data.ID != id {
		return fmt.Errorf("no OpenCode history for session %s", id)
	}
	return nil
}

func recoveryCLIArgv(harness string, argv []string, path string) []string {
	if harness == "Codex" {
		return launcher.ExclusiveCodexArgv(argv, path)
	}
	return argv
}
