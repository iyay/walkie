package harnessrt

import (
	"os"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// CallerScope reads the scope of this shell. A managed launch hands the agent its role and
// workspace; otherwise the sessions this shell's harness owns tell. Any other shell, the user's
// own terminal included, is not scoped and keeps every command as it was.
func CallerScope(c *clienv.Env) clienv.CallerScope {
	s := clienv.CallerScope{Workspaces: map[string]bool{}, Own: map[int]bool{}}
	owned, _ := SessionsOwnedBy(c, DetectIdentity())
	for _, n := range owned {
		s.Own[n] = true
	}
	role := statedir.CanonicalRole(os.Getenv("WALKIE_ROLE"))
	if ws := strings.TrimSpace(os.Getenv("WALKIE_WORKSPACE")); ws != "" && (role == "dispatcher" || role == "worker") {
		s.Workspaces[ws], s.Role = true, role
		return s
	}
	for _, n := range owned {
		d := c.SessionDir(n)
		r := statedir.SessionRole(d)
		ws := strings.TrimSpace(statedir.SessionFile(d, workspaces.File))
		if ws == "" || (r != "dispatcher" && r != "worker") {
			continue
		}
		s.Workspaces[ws] = true
		if s.Role != "dispatcher" {
			s.Role = r
		}
	}
	return s
}

// SessionsOwnedBy lists every session this shell's harness started, by the harness's own id for
// its session. hasID is false when the shell has no such id, so nothing can match.
func SessionsOwnedBy(c *clienv.Env, ident Identity) (found []int, hasID bool) {
	ids := map[string]bool{}
	if ident.ID != "" {
		ids[ident.ID] = true
	}
	// A Codex session may have been started with either id this shell has for its thread.
	if ident.Name == "Codex" {
		for _, v := range []string{os.Getenv("CODEX_THREAD_ID"), os.Getenv("CODEX_SESSION_ID")} {
			if v != "" {
				ids[v] = true
			}
		}
	}
	if len(ids) == 0 {
		return nil, false
	}
	for n := 1; n <= statedir.MaxSession; n++ {
		if !c.SessionExists(n) {
			continue
		}
		d := c.SessionDir(n)
		if strings.TrimSpace(statedir.SessionFile(d, "harness")) == ident.Name && ids[strings.TrimSpace(statedir.SessionFile(d, "harness-id"))] {
			found = append(found, n)
		}
	}
	return found, true
}
