package cmdline

import (
	"fmt"

	"walkie/internal/installer"
	"walkie/internal/wiring"
)

// Updating replaces the whole application version, helpers included, and keeps the previous
// one on disk. A refused download, a wrong target, a watched session or an interrupted
// replacement leaves the running application exactly as it was.

// integrations is the hidden command update runs on the current version's binary. It is
// not in the usage text: a person never needs it, `walkie install` does the same for them.
func (c *CLI) integrations(args []string) int {
	if len(args) != 1 || args[0] != "refresh" {
		fmt.Fprint(c.Err, UsageText)
		return 2
	}
	home := installer.HomeDir()
	for _, warning := range append(wiring.RefreshIntegrations(home), refreshLogin(home)...) {
		fmt.Fprintln(c.Out, warning)
	}
	return 0
}
