package installer

import (
	"errors"
	"strings"
	"testing"
)

func TestTmuxInstallCommandFollowsThePackageManager(t *testing.T) {
	only := func(tool string) func(string) (string, error) {
		return func(name string) (string, error) {
			if name == tool {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		}
	}
	for _, c := range []struct{ goos, tool, want string }{
		{"darwin", "brew", "brew install tmux"},
		{"darwin", "", ""},
		{"linux", "apt-get", "sudo apt-get install -y tmux"},
		{"linux", "dnf", "sudo dnf install -y tmux"},
		{"linux", "pacman", "sudo pacman -S --noconfirm tmux"},
		{"linux", "brew", ""},
		{"linux", "", ""},
		{"windows", "brew", ""},
	} {
		if got := strings.Join(TmuxInstallCommand(c.goos, only(c.tool)), " "); got != c.want {
			t.Errorf("%s with %q: %q, want %q", c.goos, c.tool, got, c.want)
		}
	}
}
