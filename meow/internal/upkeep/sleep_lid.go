package upkeep

import (
	"fmt"
	"os"
	"os/exec"
	osuser "os/user"
	"path/filepath"
	"regexp"
	"strings"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// LidCommand runs one setup command in the user's terminal, so sudo can ask for the
// password there. A variable, so a test never runs sudo or visudo.
var LidCommand = func(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

// LidCurrentUser is the user the sudoers rule names. A variable, so a test can try names
// that must never reach the rule.
var LidCurrentUser = func() (string, error) {
	u, err := osuser.Current()
	if err != nil {
		return "", err
	}
	return u.Username, nil
}

// lidSudoersFile is where the rule lives. One file of its own, so turning the switch off
// removes exactly what turning it on added.
const lidSudoersFile = "/etc/sudoers.d/walkie"

// LidPreference is the lid switch the user sets. Its absence means off.
func LidPreference(c *clienv.Env) bool {
	return statedir.FileExists(filepath.Join(c.Dir, "sleep-lid"))
}

// setLidPreference turns the lid switch on or off, the same way the sleep switch is kept.
func setLidPreference(c *clienv.Env, on bool) error {
	path := filepath.Join(c.Dir, "sleep-lid")
	if !on {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(c.Dir, 0700); err != nil {
		return err
	}
	return statedir.WriteFile(path, "on\n")
}

// lidSafeUser is every user name the rule accepts: letters, digits, dot, underscore, dash.
var lidSafeUser = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// lidAliasName is a name sudoers reads as an alias, not a user: a capital letter followed
// only by capitals, digits and underscore. The keyword ALL, meaning every user, is one too.
var lidAliasName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// lidRule is the whole sudoers rule: this user may run exactly the two pmset lines the
// daemon needs with no password, and nothing else.
func lidRule(name string) string {
	return name + " ALL=(root) NOPASSWD: /usr/bin/pmset -a disablesleep 0, /usr/bin/pmset -a disablesleep 1\n"
}

// LidOn installs the rule and only then saves the switch, so a failed install leaves the
// switch off.
func LidOn(c *clienv.Env) error {
	if err := installLidRule(); err != nil {
		return err
	}
	return setLidPreference(c, true)
}

// installLidRule checks the rule with visudo before sudo installs it, so a rule sudo
// cannot read never lands in /etc.
func installLidRule() error {
	name, err := LidCurrentUser()
	if err != nil {
		return err
	}
	// sudoers gives meaning to spaces, %, commas and more, so only safe characters may pass.
	// Safe characters alone are not enough: ALL or an alias name could still mean many users,
	// and the rule must name only this one.
	if !lidSafeUser.MatchString(name) || lidAliasName.MatchString(name) {
		return fmt.Errorf("user name %q cannot go in a sudoers rule", name)
	}
	temp, err := os.CreateTemp("", "walkie-sudoers-*")
	if err != nil {
		return err
	}
	// The temp file is removed on every path, the failed ones too.
	defer os.Remove(temp.Name())
	_, err = temp.WriteString(lidRule(name))
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := LidCommand("visudo", "-cf", temp.Name()); err != nil {
		return err
	}
	return LidCommand("sudo", "install", "-o", "root", "-g", "wheel", "-m", "0440", temp.Name(), lidSudoersFile)
}

// lidOff undoes LidOn in an order that never leaves a held value with no rule to clear it.
// The switch goes off first, so the next daemon tick stops holding. The rule goes last.
func lidOff(c *clienv.Env) error {
	if err := setLidPreference(c, false); err != nil {
		return err
	}
	record := filepath.Join(c.Dir, platform.LidHeldFile)
	if statedir.FileExists(record) {
		// Plain sudo, not sudo -n: the user is at the terminal to type the password. A
		// failure keeps the record and the rule, so the daemon or the user can still clear it.
		if err := LidCommand("sudo", "/usr/bin/pmset", "-a", "disablesleep", "0"); err != nil {
			return err
		}
		// A daemon tick may see the switch off and remove the record first. That is the
		// same end, so lid off still goes on to remove the rule.
		if err := os.Remove(record); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return LidCommand("sudo", "rm", "-f", lidSudoersFile)
}

// SleepLid runs the lid switch: on, off, or status. Each one ends by printing the switch.
func SleepLid(c *clienv.Env, args []string) int {
	if len(args) != 1 || args[0] != "on" && args[0] != "off" && args[0] != "status" {
		return SleepUsage(c)
	}
	// disablesleep and pmset exist only on a Mac. Every lid command stops here, so off a Mac
	// none of them runs sudo or changes a file.
	if !platform.LidSupported {
		fmt.Fprintln(c.Err, "walkie sleep lid: the lid hold is macOS only")
		return 1
	}
	var err error
	switch args[0] {
	case "on":
		err = LidOn(c)
	case "off":
		err = lidOff(c)
	}
	if err != nil {
		fmt.Fprintf(c.Err, "walkie sleep lid: %v\n", err)
		return 1
	}
	fmt.Fprintf(c.Out, "lid: %s\n", brief.OnOff(LidPreference(c)))
	// The lid is held only while sleep prevention is on too.
	if args[0] == "on" && !SleepPreference(c) {
		fmt.Fprintln(c.Out, "Sleep prevention is off, so nothing is held until walkie sleep on.")
	}
	return 0
}
