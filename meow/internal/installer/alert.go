package installer

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

// alertUsage is what a wrong walkie alert argument prints.
const alertUsage = "usage: walkie alert [off]\n"

// Alert is walkie alert. It runs only the phone alerts step of walkie install --custom, with
// its own questions, save and test push, so a person can turn alerts on after a short install.
// walkie alert off stops every push, as the chat command /walkie topic off does.
func Alert(c *clienv.Env, args []string) int {
	switch {
	case len(args) == 1 && args[0] == "off":
		return alertOff(c)
	case len(args) != 0:
		fmt.Fprint(c.Err, alertUsage)
		return 2
	}
	w := &Wizard{
		Home:     HomeDir(),
		StateDir: c.Dir,
		In:       bufio.NewScanner(c.In),
		Out:      c.Out,
		Color:    WantColor(c.Out, os.Getenv("NO_COLOR")),
	}
	choices := Choices{Custom: true}
	if err := w.askNotifications(&choices, 0); err != nil {
		fmt.Fprintln(c.Err, fmt.Errorf("walkie alert: %w", err))
		return 1
	}
	if err := w.prepareNotifications(choices); err != nil {
		fmt.Fprintln(c.Err, fmt.Errorf("walkie alert: cannot save the alert settings: %w", err))
		return 1
	}
	w.TestNotifications(choices)
	return 0
}

// alertOff writes off as the topic, which is what every push reads to stay quiet.
func alertOff(c *clienv.Env) int {
	if err := os.MkdirAll(c.Dir, 0700); err != nil {
		fmt.Fprintln(c.Err, fmt.Errorf("walkie alert: cannot make the state folder: %w", err))
		return 1
	}
	if err := statedir.WriteFile(filepath.Join(c.Dir, "topic"), "off\n"); err != nil {
		fmt.Fprintln(c.Err, fmt.Errorf("walkie alert: cannot save the topic: %w", err))
		return 1
	}
	fmt.Fprintln(c.Out, "Phone alerts are off. Messages still go out on WhatsApp.")
	return 0
}
