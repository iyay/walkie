package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/outbound"
	"walkie/internal/push"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// The notice loop checks every watched Claude Code session this often.
const contextNoticeEvery = 30 * time.Second

// runContextNotices tells a session group when its agent's context gets full, until the
// daemon stops.
func (s *server) runContextNotices() {
	ticker := time.NewTicker(contextNoticeEvery)
	defer ticker.Stop()
	for {
		select {
		case <-s.quit:
			return
		case <-ticker.C:
			s.checkContextNotices()
		}
	}
}

// checkContextNotices makes one pass over all sessions.
func (s *server) checkContextNotices() {
	for n := 1; n <= statedir.MaxSession; n++ {
		s.contextNoticeFor(n)
	}
}

// contextNoticeFor tells session n's group once when its context passes 80%, and once more with
// a push at 90%. Only a watched, running Claude Code session is told: nobody reads a paused one.
func (s *server) contextNoticeFor(n int) {
	d := statedir.SessionDir(s.dir, n)
	group := strings.TrimSpace(statedir.SessionFile(d, "group"))
	paused := statedir.FileExists(filepath.Join(d, "stop")) || statedir.FileExists(filepath.Join(d, "idle"))
	if group == "" || paused || strings.TrimSpace(statedir.SessionFile(d, "harness")) != "Claude Code" {
		return
	}
	if !clienv.Watched(&(&cli{Env: clienv.Env{Dir: s.dir}}).Env, n) {
		return
	}
	u, err := harnesskit.ReadContextUsage(s.dir, n)
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: context of session #%d: %v\n", n, err)
		return
	}
	// Right after a compact the size is unknown, and with no window there is no percent.
	if u.JustCompacted || u.Window == 0 {
		return
	}
	percent := u.Used * 100 / u.Window
	level := 0
	switch {
	case percent >= 90:
		level = 90
	case percent >= 80:
		level = 80
	case percent < 50:
		// The context shrank a lot without a compact line, so the notices start over.
		if u.Told > 0 {
			u.Told = 0
			_ = harnesskit.SaveContextUsage(d, u)
		}
		return
	}
	if level <= u.Told {
		return
	}
	u.Told = level
	// Without the saved level the same notice would go every 30 seconds, so no save means no
	// notice.
	if err := harnesskit.SaveContextUsage(d, u); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: context notice for session #%d: %v\n", n, err)
		return
	}
	s.groupNote(group, fmt.Sprintf("Context %d%% (%s / %s). Send /compact to clear it.", percent, harnesskit.TokenCount(u.Used), harnesskit.TokenCount(u.Window)))
	if level < 90 || statedir.FileExists(filepath.Join(d, outbound.NotifyOffFile)) {
		return
	}
	// The push title can show on a lock screen, so it holds the level and the project folder only.
	title := "Context 90%"
	if project := strings.TrimSpace(statedir.SessionFile(d, "project")); project != "" && project != workspaces.FallbackProject {
		title += " • " + project
	}
	if err := push.Ntfy(s.dir, title, fmt.Sprintf("context at %d%%", percent), "", false); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: push:", err)
	}
}
