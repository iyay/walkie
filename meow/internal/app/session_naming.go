package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
)

// validGroupName says whether a name has the form GroupNameFor makes from a listed word or a
// name picked with /rename. A name file a person or an agent edited could hold anything, and
// this text is typed into a pane.
func validGroupName(name string) bool {
	if adoptName.MatchString(name) || validCustomGroupName(name) {
		return true
	}
	m := adoptNumberName.FindStringSubmatch(name)
	return m != nil && slices.Contains(chatgroups.SessionWords, m[1])
}

// nameSession gives session n's pane, tab and harness conversation its group name. The pane
// and tab are named at once. The harness rename is typed only once the pane reads idle, so it
// never lands in the middle of the agent's turn or the user's typing.
func (s *server) nameSession(r wire.Request) daemonapi.Response {
	n, ok := statedir.ParseSession(r.To)
	d := filepath.Join(s.dir, "sessions", strconv.Itoa(n))
	if !ok || !statedir.FileExists(d) {
		return daemonapi.Fail("no such session")
	}
	// The terminal calls run after s.mu is let go, so a slow terminal never holds up other requests.
	return daemonapi.Response{OK: true, After: func() daemonapi.Response {
		s.nameNow(n, d, false)
		return daemonapi.Response{OK: true}
	}}
}

// nameNow names the pane at once and tries the harness rename once. A pane that is still busy
// is waited for: in place when the caller already runs on its own (inPlace), else on a
// goroutine of its own, so a request never waits for the agent's turn.
func (s *server) nameNow(n int, d string, inPlace bool) {
	s.nameNowTelling(n, d, inPlace, nil)
}

// nameNowTelling is nameNow for a caller that wants to hear when the harness keeps its old
// name. It returns why when that is known at once. A wait that gives up later calls tell, when
// there is one.
func (s *server) nameNowTelling(n int, d string, inPlace bool, tell func(why string)) string {
	name := clienv.GroupNameFor(&(&cli{Env: clienv.Env{Dir: s.dir}}).Env, n, "")
	if !validGroupName(name) {
		fmt.Fprintf(os.Stderr, "walkie: session #%d's name %q is not a session group name; nothing is renamed\n", n, name)
		return ""
	}
	terminals.RenameTerminal(s.dir, n, d, name)
	return s.names.Queue(&s.wakes, n, d, name, inPlace, tell)
}
