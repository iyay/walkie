package chatgroups

import (
	"os"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/launcher"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// NoteRexIfInside records the Rex server when walkie runs inside Rex, so a group made on the phone
// can offer Rex. It only adds a choice, so a failure changes nothing.
func NoteRexIfInside(c *clienv.Env) {
	if strings.TrimSpace(os.Getenv("REX_SERVER")) == "" {
		return
	}
	if server, err := terminals.RexServerFromEnv(); err == nil {
		terminals.SaveRexServer(c.Dir, server)
	}
}

func SaveLoginPath(dir, path string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return statedir.WriteFile(launcher.LoginPath(dir), path)
}

// NoteLoginPath only helps a later launch, so a failure changes nothing here. A launched agent
// has the PATH walkie handed it, and a PATH with no walkie on it came from an app, not the user's
// shell. Either would replace a good record with a worse one.
func NoteLoginPath(c *clienv.Env) {
	path := os.Getenv("PATH")
	if path == "" || strings.TrimSpace(os.Getenv("WALKIE_ROLE")) != "" {
		return
	}
	if _, err := platform.LookProgram("walkie"); err != nil {
		return
	}
	SaveLoginPath(c.Dir, path)
}
