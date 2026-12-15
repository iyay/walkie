// Package harnessrt holds what walkie knows about a harness that is running: who it is, who
// owns its session, its processes, the native apps it runs in, the Codex thread and the
// group icon.
package harnessrt

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"walkie/internal/harnesskit"
)

// Identity is the harness one walkie session belongs to.
type Identity struct {
	// Name is what the user sees, like "Claude Code" or "OMP".
	Name string
	// Tag is the one lowercase word in a message header, like "claude".
	Tag string
	// Short is the tag in the group name, like cc or oc.
	Short string
	// ID is the harness's own name for the session, empty when it gives none.
	ID string
}

// DetectIdentity reads the harness from the shell this command runs in, in the order the
// scripts always used: an explicit WALKIE_HARNESS wins, then the harness that set a variable
// for its shells. OpenCode is never guessed from a variable: its session id comes from its
// own plugin, so nothing here invents one.
func DetectIdentity() Identity {
	if name := os.Getenv("WALKIE_HARNESS"); name != "" {
		return Identity{Name: name, Tag: harnesskit.HarnessTag(name), Short: harnesskit.ShortFor(name), ID: HarnessID(name)}
	}
	switch {
	case os.Getenv("CODEX_THREAD_ID") != "":
		return Identity{Name: "Codex", Tag: "codex", Short: harnesskit.ShortFor("Codex"), ID: HarnessID("Codex")}
	case os.Getenv("PI_SESSION_ID") != "":
		return Identity{Name: "OMP", Tag: "omp", Short: harnesskit.ShortFor("OMP"), ID: HarnessID("OMP")}
	case os.Getenv("CLAUDECODE") != "":
		return Identity{Name: "Claude Code", Tag: "claude", Short: harnesskit.ShortFor("Claude Code"), ID: HarnessID("Claude Code")}
	}
	return Identity{Name: "Agent", Tag: "agent", Short: harnesskit.ShortFor("Agent")}
}

// CodexID is the id `codex queue` knows: the thread id. A shell can also set a session id
// that is a different value, and queueing to that one would reach nobody, so it is only the
// fallback when there is no thread id.
func CodexID() string {
	if v := strings.TrimSpace(os.Getenv("CODEX_THREAD_ID")); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("CODEX_SESSION_ID"))
}

// HarnessID is the harness's own name for this session under a given harness name. A harness
// sets its variable with no spaces around the id, but a person can set it by hand. Every reader
// trims the harness-id file, so the id is trimmed here too, or it would not match itself.
func HarnessID(name string) string {
	switch name {
	case "Codex":
		return CodexID()
	case "OMP", "pi":
		// pi and omp both run under PI and name their session with PI_SESSION_ID.
		return strings.TrimSpace(os.Getenv("PI_SESSION_ID"))
	case "Claude Code":
		return strings.TrimSpace(os.Getenv("CLAUDE_CODE_SESSION_ID"))
	}
	return ""
}

// maxIdentityLen is the longest harness session id walkie keeps: a long id is no id, and one
// line of state is all a session folder has room for.
const maxIdentityLen = 128

// NamedIdentity reads the harness and session id an adapter names on the command line. A
// harness with no id is fine; an id with no harness is not, since it would bind a session to
// nothing.
func NamedIdentity(name string, hasName bool, id string, hasID bool) (Identity, error) {
	ident := DetectIdentity()
	if !hasName {
		if hasID {
			return Identity{}, errors.New("--harness-id needs --harness")
		}
		return ident, nil
	}
	if harnesskit.ShortFor(name) == harnesskit.ShortFor("Agent") && name != "Agent" {
		return Identity{}, fmt.Errorf("unknown harness %q; name one of %s", name, harnesskit.HarnessNames())
	}
	if set := os.Getenv("WALKIE_HARNESS"); set != "" && set != name {
		return Identity{}, fmt.Errorf("harness %q conflicts with WALKIE_HARNESS=%q", name, set)
	}
	ident = Identity{Name: name, Tag: harnesskit.HarnessTag(name), Short: harnesskit.ShortFor(name), ID: HarnessID(name)}
	if hasID {
		if err := checkIdentityID(id); err != nil {
			return Identity{}, err
		}
		// Every reader trims the harness-id file. An id kept with spaces around it would not
		// match its own session, and a padded copy of another session's id would look free.
		ident.ID = strings.TrimSpace(id)
	}
	return ident, nil
}

// checkIdentityID refuses an id that cannot be saved as one line of state.
func checkIdentityID(id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("--harness-id needs a value")
	}
	if len(id) > maxIdentityLen {
		return fmt.Errorf("--harness-id is longer than %d characters", maxIdentityLen)
	}
	if !utf8.ValidString(id) {
		return errors.New("--harness-id is not text")
	}
	for _, r := range id {
		// A break or a control character would split the file every session keeps it in.
		if r < 32 || r == 127 || r == '\u2028' || r == '\u2029' || unicode.IsControl(r) {
			return errors.New("--harness-id must be one line")
		}
	}
	return nil
}
