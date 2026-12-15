package queue

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/launcher"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// NewSessionID is what a harness id may look like. Anything else, like a path, is refused, since
// the id is written into the session's files.
var NewSessionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// FillIntroValues keeps the start folder and the model up to date, so the intro a WhatsApp /new
// pins shows them. It runs inside the agent's own process,
// right before the move, since the daemon reads them once it sees the move. A start folder
// already there stays. A model the hook reports replaces the saved one, since the hook sees the
// live model. A value that looks wrong, or a write that fails, is skipped: the move matters more.
func FillIntroValues(d, cwd string, model json.RawMessage) {
	if strings.TrimSpace(statedir.SessionFile(d, "start-dir")) == "" {
		dir := ""
		if filepath.IsAbs(cwd) {
			dir = cwd
		} else if wd, err := os.Getwd(); err == nil {
			dir = wd
		}
		if launcher.IntroValueOK(dir) {
			statedir.WriteFile(filepath.Join(d, "start-dir"), dir+"\n")
		}
	}
	// Claude Code sends the model as a plain string, and not always. Anything else is skipped,
	// and the saved model stays. A good one replaces it: the hook knows the live model.
	var name string
	if json.Unmarshal(model, &name) == nil && launcher.IntroValueOK(name) {
		statedir.WriteFile(filepath.Join(d, "model"), name+"\n")
	}
}

// SessionOfThisProcess is the one session whose recorded harness process is the nearest harness
// above this command, with the same start time. A different harness in between owns this
// command instead, so then nothing matches. Two sessions of one process are no answer either,
// and neither is the walkie daemon or anything below it.
func SessionOfThisProcess(c *clienv.Env) int { return SessionOfProcess(c, os.Getpid()) }

func SessionOfProcess(c *clienv.Env, pid int) int {
	owners := map[int][]int{}
	for n := 1; n <= statedir.MaxSession; n++ {
		if rec, ok := ownership.SessionHarnessPID(c.SessionDir(n)); ok {
			owners[rec.Pid] = append(owners[rec.Pid], n)
		}
	}
	tree := ownership.Tree()
	for depth := 0; depth < 64 && pid > 1; depth++ {
		ppid, command, ok := tree.Look(pid)
		if !ok {
			return 0
		}
		// The daemon belongs to no session, and neither does a command it runs: the agent above
		// it only started the daemon.
		if ownership.IsDaemon(command) {
			return 0
		}
		if depth > 0 {
			if sessions := owners[pid]; len(sessions) > 0 {
				if len(sessions) != 1 {
					return 0
				}
				rec, _ := ownership.SessionHarnessPID(c.SessionDir(sessions[0]))
				if alive, why := ownership.State(rec); !alive || why != "" {
					return 0
				}
				return sessions[0]
			}
			if ownership.HarnessResume[platform.ProgramOf(command)] != "" {
				return 0
			}
		}
		pid = ppid
	}
	return 0
}
