package app

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/lifecycle"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

const (
	renameRule    = "a name has 1 to 24 letters, digits, spaces or dashes."
	renameOutside = "Rename only works in a session group: send /rename <name> there."
)

// renameMu lets one rename run at a time, so two quick renames never undo each other's name
// file when one of them fails.
var renameMu sync.Mutex

// renameWord reads a message as /rename and returns the text after the word. Only a whole typed
// message counts, and the word must end at a space or the end, so "/renamed the plan" stays an
// order. A swipe-reply, a forward, a reaction or media is always an order for the agent.
func renameWord(m wire.InMsg) (string, bool) {
	if m.Forwarded || m.Quoted != "" || m.Kind == "reaction" || m.Target != "" || m.Image != nil || m.Voice != nil || m.Attachment != nil {
		return "", false
	}
	text := strings.TrimLeftFunc(m.Text, unicode.IsSpace)
	const word = "/rename"
	if len(text) < len(word) || !strings.EqualFold(text[:len(word)], word) {
		return "", false
	}
	rest := text[len(word):]
	if rest != "" && !unicode.IsSpace([]rune(rest)[0]) {
		return "", false
	}
	return rest, true
}

// catchRename takes a /rename and says so. It runs before the hold, like help, so it works while
// a hold is open and while the session is paused. The work runs with s.mu let go, since a group
// rename talks to WhatsApp.
func (s *server) catchRename(m wire.InMsg, st delivery.SessionState) bool {
	raw, ok := renameWord(m)
	if !ok {
		return false
	}
	s.mu.Lock()
	echo, _, n := lifecycle.WordPlace(st, m)
	s.mu.Unlock()
	if echo {
		return false
	}
	if n == 0 {
		s.background(func() { s.groupNote(m.Chat, renameOutside) })
		return true
	}
	s.background(func() { s.groupNote(m.Chat, s.renameSession(n, m.Chat, raw)) })
	return true
}

// renameSession gives session n the name the user typed and returns the reply. With no name it
// picks a new session word, the same pick a new group gets. Every refusal leaves the name file
// and the group as they were.
func (s *server) renameSession(n int, group, raw string) string {
	pick := strings.TrimSpace(raw) == ""
	text, ok := renameText(raw)
	if !pick && !ok {
		return "Not renamed: " + renameRule
	}
	renameMu.Lock()
	c := &cli{Env: clienv.Env{Dir: s.dir}}
	// The pick runs under the lock, so two quick renames never take the same word. This session
	// holds its own word, so lifecycle.PickName gives it back only when this session counts as dead.
	if pick {
		if text = lifecycle.PickName(&c.Env, chatgroups.SessionWords); text == "" {
			renameMu.Unlock()
			return "Not renamed: every session word is taken."
		}
	}
	if other := lifecycle.NameHolder(&c.Env, text, n); other != 0 {
		renameMu.Unlock()
		return fmt.Sprintf("Not renamed: session #%d already uses that name.", other)
	}
	d := statedir.SessionDir(s.dir, n)
	path := filepath.Join(d, "name")
	old := strings.TrimSpace(statedir.SessionFile(d, "name"))
	if err := statedir.WriteFile(path, text+"\n"); err != nil {
		renameMu.Unlock()
		return "Not renamed: " + brief.Line(err.Error())
	}
	name := clienv.GroupNameFor(&c.Env, n, "")
	ctx, cancel := context.WithTimeout(context.Background(), chatgroups.RenameTimeout)
	err := s.wa.Rename(ctx, group, name)
	cancel()
	if err != nil {
		// The group kept its old name, so the name file goes back too and nothing else changes.
		lifecycle.RestoreName(n, path, old)
		renameMu.Unlock()
		return "Not renamed: the group name could not change: " + brief.Line(err.Error())
	}
	// The name file and the group agree now. The pane can be slow, so other renames need not wait for it.
	renameMu.Unlock()
	// A pane that stays busy gives up long after this reply, so that answer comes on its own line.
	// A later /rename may swap the name it waits with, so the line names no name.
	why := s.nameNowTelling(n, d, false, func(why string) {
		s.groupNote(group, "The harness did not take the new name: "+why)
	})
	if _, ok := harnessrt.HarnessRename[strings.TrimSpace(statedir.SessionFile(d, "harness"))]; !ok {
		return "Renamed to " + name + ". The harness keeps its own name."
	}
	if why != "" {
		return "Renamed to " + name + ". The harness did not take the name: " + why
	}
	return "Renamed to " + name + ". The harness follows once it is idle."
}

// renameMax keeps a group name short enough to read on a phone.
const renameMax = 24

// renameChars is every character a picked name may hold. The name is typed into a harness pane
// as keys, so anything that could mean more than text there stays out.
var renameChars = regexp.MustCompile(`^[A-Za-z0-9 -]+$`)

// customGroupName is a group name with the number and a picked name, like "#4 api work".
var customGroupName = regexp.MustCompile(`^#[0-9]{1,2} (.+)$`)

// renameText cleans a name the user typed and says whether it may be used. Spaces at the ends
// go, and a run of spaces becomes one, so the name looks the same everywhere it shows.
func renameText(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	// Fields splits on every kind of space. Inside the name only a plain space may stand, so a
	// tab, a new line or a no-break space fails instead of turning into a space.
	for _, r := range trimmed {
		if unicode.IsSpace(r) && r != ' ' {
			return "", false
		}
	}
	text := strings.Join(strings.Fields(trimmed), " ")
	if text == "" || len(text) > renameMax || !renameChars.MatchString(text) {
		return "", false
	}
	return text, true
}

// validCustomGroupName says whether a group name is the number and a picked name that the name
// rule takes as it stands, so no cleaning hides a different text.
func validCustomGroupName(name string) bool {
	m := customGroupName.FindStringSubmatch(name)
	if m == nil {
		return false
	}
	text, ok := renameText(m[1])
	return ok && text == m[1]
}
