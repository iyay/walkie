package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"walkie/internal/brief"
	"walkie/internal/harnesskit"
	"walkie/internal/platform"
	"walkie/internal/terminals"
)

// opencodeProgram is the opencode a launch runs. A launchd daemon has a short PATH, so the login
// PATH walkie saved decides: a program the user installed in their own folders is found there and
// nowhere else.
func opencodeProgram(loginPath string) string {
	for _, dir := range filepath.SplitList(loginPath) {
		if dir == "" {
			continue
		}
		found := filepath.Join(dir, "opencode")
		if info, err := os.Stat(found); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return found
		}
	}
	if program, err := platform.LookProgram("opencode"); err == nil {
		return program
	}
	// Nothing found: the name alone gives the caller a "not found in PATH" error that names it.
	return "opencode"
}

// OpencodeAPI runs one `opencode api` call. A var, so a test never starts a real OpenCode.
var OpencodeAPI = RunOpencodeAPI

// RunOpencodeAPI runs one `opencode api` call in a folder. The program is resolved before the child
// starts, since exec looks it up on this process's PATH and never on the child's, and the login
// PATH also goes to the child so a wrapper script finds what it needs.
func RunOpencodeAPI(ctx context.Context, state, dir string, argv []string) (string, error) {
	return runOpencodeAPI(ctx, state, dir, argv, opencodeWaitDelay)
}

// opencodeWaitDelay is how long a finished or killed opencode gets to let go of its pipes. The
// launch lock is held meanwhile, so a short wait keeps it from being held by a stray child.
const opencodeWaitDelay = 2 * time.Second

// runOpencodeAPI is RunOpencodeAPI with the wait delay named, so a test can use a short one.
func runOpencodeAPI(ctx context.Context, state, dir string, argv []string, delay time.Duration) (string, error) {
	path := LoadLoginPath(state)
	cmd := exec.CommandContext(ctx, opencodeProgram(path), append([]string{"api"}, argv...)...)
	cmd.Dir = dir
	// A child of opencode can keep the pipes open after opencode dies. The launch lock is held
	// around this call, so the wait for those pipes has to end.
	cmd.WaitDelay = delay
	cmd.Env = withoutSessionVars(os.Environ())
	if path != "" {
		cmd.Env = append(cmd.Env, "PATH="+path)
	}
	// Output drops stderr, and an OpenCode refusal says why only there, so it is kept.
	var refused bytes.Buffer
	cmd.Stderr = &refused
	out, err := cmd.Output()
	// ErrWaitDelay means opencode exited clean and something else held the pipes: the answer is whole.
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		// Only the method and path go into the error: the body holds the group and the launch token
		// and would push the reason past what a group note keeps.
		method := strings.Join(argv[:min(2, len(argv))], " ")
		line := brief.FirstLine(strings.TrimSpace(refused.String()))
		if line == "" {
			return "", fmt.Errorf("opencode api %s: %w", method, err)
		}
		return "", fmt.Errorf("opencode api %s: %w: %s", method, err, line)
	}
	return string(out), nil
}

// OpencodeSession creates the session a managed launch runs in and returns its id. A failed or
// unreadable answer starts nothing, so the launch is still free to try again.
func OpencodeSession(ctx context.Context, state, dir string) (string, error) {
	body, err := json.Marshal(map[string]any{"location": map[string]string{"directory": dir}})
	if err != nil {
		return "", err
	}
	out, err := OpencodeAPI(ctx, state, dir, []string{"POST", "/api/session", "-d", string(body)})
	if err != nil {
		return "", err
	}
	var made struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &made); err != nil {
		return "", fmt.Errorf("opencode api made no session: %v", err)
	}
	// The id goes into an API path and the program's arguments.
	if !harnesskit.OpenCodeSessionID.MatchString(made.Data.ID) {
		return "", errors.New("opencode api made no session")
	}
	return made.Data.ID, nil
}

// PrepareOpencode makes the OpenCode session a managed launch runs in and points the launch at it:
// opencode --prompt fills the input box and never submits, so walkie starts the agent through the
// plugin command. Every other harness, and one launch.json names itself, runs as given.
func PrepareOpencode(ctx context.Context, state string, cfg harnesskit.LaunchConfig, harness string, spec *terminals.LaunchSpec) (string, error) {
	if harness != "OpenCode" || cfg.Named(harness) {
		return "", nil
	}
	session, err := OpencodeSession(ctx, state, spec.Dir)
	if err != nil {
		return "", err
	}
	spec.Argv = append(spec.Argv, "--session", session)
	return session, nil
}

// OpencodeLaunchText is the launch JSON the plugin reads: the folder, and the identity the started
// tab must bind to, or the claim a recovered tab shows back. It holds only the keys the plugin accepts.
func OpencodeLaunchText(spec terminals.LaunchSpec) string {
	body := map[string]string{"dir": spec.Dir}
	for _, key := range []string{"WALKIE_WORKSPACE", "WALKIE_ROLE", "WALKIE_LAUNCH", "WALKIE_GROUP", RecoveryEnv} {
		if v := spec.Env[key]; v != "" {
			body[key] = v
		}
	}
	data, err := json.Marshal(body)
	if err != nil {
		return "{}"
	}
	return string(data)
}

// opencodeCommandTimeout bounds the one command that starts walkie in the launched tab.
var opencodeCommandTimeout = 2 * time.Minute

// OpencodeSends counts the sends still running, so a CLI can stay alive for them. The daemon lives
// on and never waits.
var OpencodeSends sync.WaitGroup

// SendOpencodeLaunch tells the created session to start walkie. It runs in the background and
// outside the launch's context: a slow or failed command may still have started walkie, so it
// never undoes a launch that already happened. note hears a failure, when anyone can be told.
func SendOpencodeLaunch(state, session string, spec terminals.LaunchSpec, note func(error)) {
	OpencodeSends.Add(1)
	go func() {
		defer OpencodeSends.Done()
		ctx, cancel := context.WithTimeout(context.Background(), opencodeCommandTimeout)
		defer cancel()
		body, err := json.Marshal(map[string]string{"name": "walkie-launch", "text": OpencodeLaunchText(spec)})
		if err == nil {
			_, err = OpencodeAPI(ctx, state, spec.Dir, []string{"POST", "/api/session/" + session + "/command", "-d", string(body)})
		}
		if err == nil {
			return
		}
		fmt.Fprintln(os.Stderr, "walkie: opencode launch command:", err)
		if note != nil {
			note(err)
		}
	}()
}
