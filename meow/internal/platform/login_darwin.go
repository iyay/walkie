//go:build darwin

package platform

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"walkie/internal/statedir"
)

// ExecLookPath and ExecCommand are the two process calls login needs, named so a test can
// describe a machine without one.
var (
	ExecLookPath = exec.LookPath
	ExecCommand  = exec.Command
)

// DefaultLoginPlan is the macOS launchd agent this release owns. RunAtLoad starts the daemon
// at login, and KeepAlive restarts it after a crash but not after a clean exit; both are
// user-level, so no sudo is involved and nothing changes for other accounts.
func DefaultLoginPlan() LoginPlan {
	exe, _ := statedir.ExePath()
	return LoginPlanFor(exe)
}

// LoginPlanFor is the agent that starts the walkie binary at exe.
func LoginPlanFor(exe string) LoginPlan {
	state, _ := statedir.Path()
	content := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.walkie-skill.daemon</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>daemon</string>
    <string>%s</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>WALKIE_STATE</key><string>%s</string>
    <key>PATH</key><string>/usr/bin:/bin:/usr/sbin:/opt/homebrew/bin</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
  <key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, xmlEscape(exe), xmlEscape(state), xmlEscape(state), xmlEscape(state+"/daemon.log"))
	return LoginPlan{
		Path:      "Library/LaunchAgents/com.walkie-skill.daemon.plist",
		Content:   content,
		Marks:     []string{"<string>" + xmlEscape(exe) + "</string>", "<string>" + xmlEscape(state) + "</string>"},
		NeedsPath: true,
		Load:      [][]string{{"launchctl", "load", "-w"}},
		Unload:    [][]string{{"launchctl", "unload", "-w"}},
		// launchd keeps the definition it loaded and refuses to load the file again.
		Forget: [][]string{{"launchctl", "unload", "-w"}},
		// The old release's agent started the old binary; two agents would open two connections.
		Remove: []string{"Library/LaunchAgents/com.walkie-skill.meow.plist"},
	}
}

// StartCommand starts the loaded agent now. The agent is looked up by its label in
// this user's login domain, so it works wherever the plist file lives.
func StartCommand() []string {
	return []string{"launchctl", "kickstart", fmt.Sprintf("gui/%d/com.walkie-skill.daemon", os.Getuid())}
}

// RestartCommand stops the running daemon and starts it again through its agent. It
// sets no off mark, so each session's watcher gets back in on its own.
func RestartCommand() []string {
	return []string{"launchctl", "kickstart", "-k", fmt.Sprintf("gui/%d/com.walkie-skill.daemon", os.Getuid())}
}

// xmlEscape makes a path safe inside a plist string.
func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return r.Replace(s)
}
