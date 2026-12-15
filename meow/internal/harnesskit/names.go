// Package harnesskit holds what walkie knows about each harness that needs no server: its
// names, tags and words, its failure text, the command it starts with and how a reply is
// handed to it.
package harnesskit

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"walkie/internal/ownership"
	"walkie/internal/terminals"
)

// HarnessTags are the harnesses this release supports and the tag each uses in a group name.
// A harness nobody names here still gets a name and a header tag, but the group tag is ag.
var HarnessTags = []struct {
	Name, Short string
}{
	{"Claude Code", "cc"},
	{"Codex", "cx"},
	{"OMP", "op"},
	{"pi", "pi"},
	{"OpenCode", "oc"},
	{"Agent", "ag"},
}

// ShortFor is the group tag for a harness name, ag for any name nobody lists.
func ShortFor(name string) string {
	for _, h := range HarnessTags {
		if h.Name == name {
			return h.Short
		}
	}
	return "ag"
}

// HarnessTag is the short name in a message header, like "claude" in [claude @2 · label].
// One lowercase ASCII word with no brackets, so the header stays easy to spot.
func HarnessTag(name string) string {
	var b strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			continue
		}
		if b.Len() > 0 && !strings.HasSuffix(b.String(), " ") {
			b.WriteByte(' ')
		}
	}
	words := strings.Fields(b.String())
	if len(words) == 0 {
		return "agent"
	}
	return strings.ToLower(words[0])
}

// NativeTerminal is the destination a group gets when it asks for the harness's desktop app:
// "app", or "native" for the same. It is never a terminal backend.
const NativeTerminal = "app"

// HarnessWords are the words a user types for each harness.
var HarnessWords = map[string]string{"claude": "Claude Code", "codex": "Codex", "omp": "OMP", "pi": "pi", "opencode": "OpenCode"}

// LaunchTuning is the model and effort a phone group asked its agent to start with. Empty means
// the harness picks its own.
type LaunchTuning struct{ Model, Effort string }

// EffortWords are every effort or thinking level any harness takes. Such a word is always read as
// an effort, so "pi rex minimal" can never start pi on a model named minimal.
var EffortWords = []string{"off", "none", "minimal", "low", "medium", "high", "xhigh", "max", "auto"}

// modelWord is the only shape a model word may have. It goes onto a command line, so it must not
// look like a flag, and it has no quote, space, colon or shell character.
var modelWord = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,63}$`)

func IsTerminalWord(word string) bool {
	return word == NativeTerminal || word == "native" || slices.Contains(terminals.Backends, word)
}

// IsModelWord says whether a word may name a model: the plain pattern, and no word that means
// something else in a reply.
func IsModelWord(word string) bool {
	_, harness := HarnessWords[word]
	return modelWord.MatchString(word) && word != "ok" && !harness && !IsTerminalWord(word) && !slices.Contains(EffortWords, word)
}

// HarnessError is one failed turn, as the hook or extension of a harness reported it.
type HarnessError struct {
	Kind  string    `json:"kind"`
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
	Final bool      `json:"final"`
}

// ResumeFor is the command that resumes a harness session, bare when no id is known.
func ResumeFor(program, id string) string {
	cmd := ownership.HarnessResume[program]
	if cmd == "" {
		return program
	}
	if id == "" {
		return program
	}
	if strings.HasSuffix(cmd, "=") {
		return cmd + id
	}
	return cmd + " " + id
}

// CodexThreadID is the shape of a thread id walkie accepts: it becomes part of a file path,
// so it has no slash, no dot-dot and no control character.
var CodexThreadID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// FollowsWordRules says whether a kept model and effort still pass the rules of a reply. The
// files can be changed by hand, and their words land on a command line.
func (t LaunchTuning) FollowsWordRules() bool {
	return (t.Model == "" || IsModelWord(t.Model)) && (t.Effort == "" || slices.Contains(EffortWords, t.Effort))
}

// HarnessNames lists the supported harness names, for an error that says what to type.
func HarnessNames() string {
	names := make([]string, 0, len(HarnessTags))
	for _, h := range HarnessTags {
		names = append(names, h.Name)
	}
	return strings.Join(names, ", ")
}

// NativeAppIDs are the app bundles each harness can run inside. Codex runs in the ChatGPT app,
// whose bundle is com.openai.codex; Claude Code runs in the Claude app.
var NativeAppIDs = map[string]string{
	"Codex":       "com.openai.codex",
	"Claude Code": "com.anthropic.claudefordesktop",
}
