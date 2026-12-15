//go:build linux

package platform

import (
	"fmt"
	"os/exec"
	"strings"

	"walkie/internal/statedir"
)

// ExecLookPath and ExecCommand are the two process calls login needs.
var (
	ExecLookPath = exec.LookPath
	ExecCommand  = exec.Command
)

// DefaultLoginPlan is the systemd user unit this release owns. It is user-scoped, so it
// needs no sudo, and Restart=on-failure keeps the daemon alive after a crash without starting
// a second one when it exits cleanly. KillMode=process stops only the daemon, so a watcher it
// woke from WhatsApp keeps running when the daemon restarts.
func DefaultLoginPlan() LoginPlan {
	exe, _ := statedir.ExePath()
	return LoginPlanFor(exe)
}

// LoginPlanFor is the unit that starts the walkie binary at exe.
func LoginPlanFor(exe string) LoginPlan {
	state, _ := statedir.Path()
	content := fmt.Sprintf(`[Unit]
Description=walkie WhatsApp daemon

[Service]
Type=simple
ExecStart="%s" daemon "%s"
Environment=WALKIE_STATE=%s
Restart=on-failure
RestartSec=10
KillMode=process

[Install]
WantedBy=default.target
`, systemdQuote(exe), systemdQuote(state), systemdQuote(state))
	return LoginPlan{
		Path:    ".config/systemd/user/walkie.service",
		Content: content,
		Marks:   []string{`ExecStart="` + systemdQuote(exe) + `" daemon "` + systemdQuote(state) + `"`},
		Load: [][]string{
			{"systemctl", "--user", "daemon-reload"},
			{"systemctl", "--user", "enable", "--now", "walkie.service"},
		},
		Unload: [][]string{
			{"systemctl", "--user", "disable", "--now", "walkie.service"},
		},
		// The old release's unit started the old binary; two units would open two connections.
		Remove: []string{".config/systemd/user/walkie-meow.service"},
	}
}

// StartCommand starts the installed unit now.
func StartCommand() []string {
	return []string{"systemctl", "--user", "start", "walkie.service"}
}

// RestartCommand stops the running daemon and starts it again through its unit. It
// sets no off mark, so each session's watcher gets back in on its own.
func RestartCommand() []string {
	return []string{"systemctl", "--user", "restart", "walkie.service"}
}

// systemdQuote makes a path safe inside a unit's ExecStart. A double-quoted argument in a
// unit file takes backslash escapes, and a quote or backslash inside must be escaped.
func systemdQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`)
	return r.Replace(s)
}
