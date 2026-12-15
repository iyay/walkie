package workspaces

import (
	"strings"

	"walkie/internal/statedir"
)

// SharedHarnessProcess says whether session folder d runs in OpenCode. One OpenCode service
// runs every session, so its recorded process lives on after the tab is gone and started long
// before any launch: it proves nothing about this session.
func SharedHarnessProcess(d string) bool {
	return strings.TrimSpace(statedir.SessionFile(d, "harness")) == "OpenCode"
}
