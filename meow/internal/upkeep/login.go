package upkeep

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// LoginPlanFor builds the plan for this platform. A variable so a future installer can show
// it before writing anything.
var LoginPlanFor = platform.DefaultLoginPlan

// HomePath makes a plan path absolute under the user's home.
func HomePath(rel string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, rel), nil
}

// LoginFile is where the service file lives, absolute.
func LoginFile(plan platform.LoginPlan) (string, error) {
	return HomePath(plan.Path)
}

// LoginRunner runs one user-service command. A variable, so a test never touches launchd or
// systemd on the machine it runs on.
var LoginRunner = func(name string, args ...string) error {
	return runServiceCommand(name, args...)
}

// CheckServicePath refuses a path the service file cannot carry safely: a control character
// or a quote would break the file or, worse, inject another setting.
func CheckServicePath(path string) error {
	if path == "" {
		return errors.New("the walkie path is empty")
	}
	for _, r := range path {
		if r < 32 || r == 127 || r == '"' || r == '\'' || r == '\u2028' || r == '\u2029' {
			return fmt.Errorf("the walkie path %q cannot go in a service file", path)
		}
	}
	return nil
}

// Login runs the start-at-login option: on, off, status, or plan.
func Login(c *clienv.Env, args []string) int {
	usage := func() int {
		fmt.Fprint(c.Err, "usage: walkie login on | off | status | plan\n")
		return 2
	}
	if len(args) != 1 {
		return usage()
	}
	plan := LoginPlanFor()
	switch args[0] {
	case "plan":
		path, err := LoginFile(plan)
		if err != nil {
			fmt.Fprintf(c.Err, "walkie login: %v\n", err)
			return 1
		}
		fmt.Fprintf(c.Out, "%s\n\n%s", path, plan.Content)
		return 0
	case "status":
		path, err := LoginFile(plan)
		if err != nil {
			fmt.Fprintf(c.Err, "walkie login: %v\n", err)
			return 1
		}
		if _, err := os.Stat(path); err == nil {
			fmt.Fprintln(c.Out, "start at login: on")
		} else {
			fmt.Fprintln(c.Out, "start at login: off (walkie starts on demand)")
		}
		return 0
	case "on":
		return LoginOn(c, plan)
	case "off":
		return loginOff(c, plan)
	}
	return usage()
}

// ServiceArgs is one plan command with the file path only when that platform's tool takes it.
func ServiceArgs(plan platform.LoginPlan, command []string, path string) []string {
	args := append([]string{}, command[1:]...)
	if plan.NeedsPath {
		args = append(args, path)
	}
	return args
}

// unloadArgs is one unload command for the file being removed. launchd takes that path;
// systemd names the unit, and the old file's base name is the unit it must disable.
func unloadArgs(plan platform.LoginPlan, command []string, path string) []string {
	args := append([]string{}, command[1:]...)
	if plan.NeedsPath {
		return append(args, path)
	}
	if len(args) > 0 {
		args[len(args)-1] = filepath.Base(path)
	}
	return args
}

// LoginOn writes this release's service file and registers it. It is idempotent: the same
// bytes are written again, and an older Walkie-owned source is removed first so two services
// can never start the daemon twice.
func LoginOn(c *clienv.Env, plan platform.LoginPlan) int {
	path, err := LoginFile(plan)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie login: %v\n", err)
		return 1
	}
	if err := CheckServicePath(path); err != nil {
		fmt.Fprintf(c.Err, "walkie login: %v\n", err)
		return 1
	}
	// An older release's service must go before this one, or both would start a daemon.
	for _, rel := range plan.Remove {
		old, err := HomePath(rel)
		if err != nil {
			continue
		}
		if _, err := os.Stat(old); err != nil {
			continue
		}
		for _, args := range plan.Unload {
			if err := LoginRunner(args[0], unloadArgs(plan, args, old)...); err != nil {
				// A service the platform already forgot is not an error: the file still goes.
				fmt.Fprintf(c.Err, "walkie login: could not unload the old service: %v\n", err)
			}
		}
		if err := os.Remove(old); err != nil {
			fmt.Fprintf(c.Err, "walkie login: could not remove %s: %v\n", old, err)
			return 1
		}
	}
	forgetChanged(plan, path, c.Err)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		fmt.Fprintf(c.Err, "walkie login: %v\n", err)
		return 1
	}
	if err := statedir.WriteFile(path, plan.Content); err != nil {
		fmt.Fprintf(c.Err, "walkie login: %v\n", err)
		return 1
	}
	for _, args := range plan.Load {
		if err := LoginRunner(args[0], ServiceArgs(plan, args, path)...); err != nil {
			fmt.Fprintf(c.Err, "walkie login: the service was written but not loaded: %v\n", err)
			return 1
		}
	}
	fmt.Fprintln(c.Out, "start at login: on")
	return 0
}

// forgetChanged makes the service manager drop the loaded service when its file is about to
// get other bytes. A manager that keeps the definition it loaded would else go on running the
// old one until the next login.
func forgetChanged(plan platform.LoginPlan, path string, errOut io.Writer) {
	data, err := os.ReadFile(path)
	if err != nil || string(data) == plan.Content {
		// No file yet, or nothing changes: there is nothing to forget.
		return
	}
	for _, args := range plan.Forget {
		if err := LoginRunner(args[0], ServiceArgs(plan, args, path)...); err != nil {
			// A service that was never loaded cannot be dropped. The write and the load go on.
			fmt.Fprintf(errOut, "walkie login: could not unload the changed service: %v\n", err)
		}
	}
}

// loginOff unregisters and removes only the file this release owns.
func loginOff(c *clienv.Env, plan platform.LoginPlan) int {
	path, err := LoginFile(plan)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie login: %v\n", err)
		return 1
	}
	if _, err := os.Stat(path); err == nil {
		for _, args := range plan.Unload {
			if err := LoginRunner(args[0], ServiceArgs(plan, args, path)...); err != nil {
				fmt.Fprintf(c.Err, "walkie login: could not unload the service: %v\n", err)
			}
		}
		if err := os.Remove(path); err != nil {
			fmt.Fprintf(c.Err, "walkie login: %v\n", err)
			return 1
		}
	}
	fmt.Fprintln(c.Out, "start at login: off (walkie starts on demand)")
	return 0
}

// runServiceCommand runs one user-service command and reports its output as the error, so a
// refused registration says why.
func runServiceCommand(name string, args ...string) error {
	if _, err := platform.ExecLookPath(name); err != nil {
		return fmt.Errorf("%s is not available here", name)
	}
	out, err := platform.ExecCommand(name, args...).CombinedOutput()
	if err != nil {
		text := strings.TrimSpace(string(out))
		if text == "" {
			return err
		}
		return errors.New(text)
	}
	return nil
}
