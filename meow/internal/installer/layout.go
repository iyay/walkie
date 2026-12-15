package installer

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
)

// The layout says how sessions are organised on this machine. Simple gives every session its
// own group in one community. By project gives each Git repository its own community, with a
// dispatcher agent if the user wants one, and those agents run in a background tmux session.

const (
	LayoutSimple    = "simple"
	LayoutByProject = "by-project"
)

// LayoutPath is where the wizard saves its layout answer. A start reads it to decide whether
// it makes a workspace.
func LayoutPath(dir string) string { return filepath.Join(dir, "layout") }

// CommunityName is what the Simple layout's one community is called on the phone, so setup
// and a repair keep the same name.
const CommunityName = "Walkie"

// CanonicalHarness is the harness name workspace records and launch.json use, so "omp" from the
// install list becomes "OMP". A name nobody lists stays as it is.
func CanonicalHarness(name string) string {
	for _, h := range harnesskit.HarnessTags {
		if strings.EqualFold(h.Name, name) {
			return h.Name
		}
	}
	return name
}

// TmuxInstallCommand is the command that installs tmux with the package manager found, or nil
// when none is known. Linux package managers need root, so they go through sudo.
func TmuxInstallCommand(goos string, lookPath func(string) (string, error)) []string {
	has := func(name string) bool { _, err := lookPath(name); return err == nil }
	switch {
	case goos == "darwin" && has("brew"):
		return []string{"brew", "install", "tmux"}
	case goos != "linux":
		return nil
	case has("apt-get"):
		return []string{"sudo", "apt-get", "install", "-y", "tmux"}
	case has("dnf"):
		return []string{"sudo", "dnf", "install", "-y", "tmux"}
	case has("pacman"):
		return []string{"sudo", "pacman", "-S", "--noconfirm", "tmux"}
	}
	return nil
}

// Layout is the layout the install saved. A machine with none, or anything else, is Simple.
func Layout(c *clienv.Env) string {
	data, err := os.ReadFile(LayoutPath(c.Dir))
	if err != nil && !os.IsNotExist(err) {
		// Say so, or a By project machine would quietly act as Simple.
		fmt.Fprintf(c.Err, "the saved layout cannot be read, so this start uses Simple: %v\n", err)
	}
	if err == nil && strings.TrimSpace(string(data)) == LayoutByProject {
		return LayoutByProject
	}
	return LayoutSimple
}
