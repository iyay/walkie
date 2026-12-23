package upkeep

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
)

// shellOnFile marks that the user lets a WhatsApp message run a shell command. With no file
// nothing runs, so a new install starts off.
const shellOnFile = "shell-on"

// shellWarning is what the user reads before the question.
const shellWarning = `A WhatsApp message that starts with ! will run as a shell command on this computer, from every walkie group.
Whoever can write as you on WhatsApp can then run what you can run, and walkie asks nothing first.
`

// ShellOn says whether a WhatsApp message may run a shell command. Any doubt reads as no.
func ShellOn(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, shellOnFile))
	return err == nil && info.Mode().IsRegular()
}

// ShellSwitch allows commands from WhatsApp or stops them, or says which it is.
func ShellSwitch(c *clienv.Env, args []string) int {
	return shellSwitch{c, isTerminal}.run(args)
}

// shellSwitch is one run of the command. terminal says whether a person can answer on in.
type shellSwitch struct {
	*clienv.Env
	terminal func(in io.Reader) bool
}

func (s shellSwitch) run(args []string) int {
	var err error
	switch strings.Join(args, " ") {
	case "":
	case "on":
		why, yes := s.refusal(), false
		if why == "" && !ShellOn(s.Dir) {
			yes, why = s.confirmed()
		}
		if why != "" {
			fmt.Fprintln(s.Err, "walkie shell: "+why)
			return 1
		}
		if yes {
			err = statedir.WriteFile(filepath.Join(s.Dir, shellOnFile), "")
		}
	case "off":
		if err = os.Remove(filepath.Join(s.Dir, shellOnFile)); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	default:
		fmt.Fprintln(s.Err, "usage: walkie shell [on|off]")
		return 2
	}
	if err != nil {
		fmt.Fprintf(s.Err, "walkie shell: cannot save the setting: %v\n", err)
		return 1
	}
	state := "off"
	if ShellOn(s.Dir) {
		state = "on"
	}
	fmt.Fprintln(s.Out, state)
	return 0
}

// refusal is why this shell may not turn commands on, or nothing. An agent can be asked to do it
// from WhatsApp, and then the user never made the choice at the computer. It stops a mistaken
// order, not an agent that hides what it is.
func (s shellSwitch) refusal() string {
	if harnessrt.DetectIdentity().Name != "Agent" || os.Getenv("WALKIE_ROLE") != "" {
		return "an agent cannot turn this on. Run it yourself in a terminal of your own."
	}
	if !s.terminal(s.In) {
		return noAnswer
	}
	return ""
}

// noAnswer is the refusal when no person can answer the question.
const noAnswer = "this needs your answer in a terminal."

// confirmed asks the user. Everything but a typed yes is a no. When no line comes at all, why says
// so.
func (s shellSwitch) confirmed() (yes bool, why string) {
	fmt.Fprint(s.Out, shellWarning+"Allow it? [y/N] ")
	answer, err := bufio.NewReader(s.In).ReadString('\n')
	if err != nil {
		fmt.Fprintln(s.Out)
		return false, noAnswer
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", ""
}

// isTerminal says whether in is a terminal and not a file or a pipe. /dev/null passes too, and
// then the question gets no answer, which is a refusal.
func isTerminal(in io.Reader) bool {
	f, ok := in.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
