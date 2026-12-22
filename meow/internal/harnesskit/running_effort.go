package harnesskit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// EffortSep sits between a model and its effort, like "Opus 5.6 · xhigh".
const EffortSep = " · "

// effortLine holds the fields the harnesses write their effort in.
type effortLine struct {
	Type          string `json:"type"`
	Sidechain     bool   `json:"isSidechain"`
	Effort        string `json:"effort"`
	ThinkingLevel string `json:"thinkingLevel"`
	Payload       struct {
		Effort string `json:"effort"`
	} `json:"payload"`
}

// effortRecord is how one harness writes the effort it runs in the file of a conversation.
type effortRecord struct {
	// mark is text every such line holds, so the other lines are not parsed.
	mark string
	// read gives the line's effort, and whether the line says anything about it.
	read func(effortLine) (string, bool)
}

var thinkingLevels = effortRecord{"thinking_level_change", func(l effortLine) (string, bool) {
	return l.ThinkingLevel, l.Type == "thinking_level_change"
}}

// effortRecords leaves OpenCode out: it keeps no file, and its service names the effort.
var effortRecords = map[string]effortRecord{
	"Claude Code": {`"effort"`, func(l effortLine) (string, bool) {
		// A subagent can run another effort than the session it works for.
		return l.Effort, l.Type == "assistant" && !l.Sidechain && l.Effort != ""
	}},
	// A Codex turn that names no effort runs the default, so it ends the effort before it.
	"Codex": {"turn_context", func(l effortLine) (string, bool) { return l.Payload.Effort, l.Type == "turn_context" }},
	"OMP":   thinkingLevels,
	"pi":    thinkingLevels,
}

// RunningEffort is the effort a conversation runs, as its harness has it on record, or empty when
// walkie cannot tell. It never asks the agent and never looks at what the user typed.
func RunningEffort(harness, id, codexHome string) string {
	// The id becomes part of a file search, so it must be a plain id of that harness.
	if known, ok := RecoveryResume[harness]; !ok || !known.ID.MatchString(id) {
		return ""
	}
	if harness == "OpenCode" {
		model, err := OpenCodeModelFor(id)
		if err != nil {
			return ""
		}
		_, effort := SplitEffort(model)
		return effort
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	pattern := HistoryPattern(home, harness, id, codexHome)
	// With no Codex home the search would run in whatever folder walkie is in.
	if !filepath.IsAbs(pattern) {
		return ""
	}
	// The only error is a bad pattern, and that finds nothing too.
	found, _ := filepath.Glob(pattern)
	if len(found) == 0 {
		return ""
	}
	return knownEffort(lastEffort(found[0], effortRecords[harness]))
}

// lastEffort is the effort of the last whole line that names one. A file that cannot be read
// names none.
func lastEffort(path string, record effortRecord) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	last := ""
	r := bufio.NewReader(f)
	for {
		raw, err := r.ReadBytes('\n')
		if err != nil {
			// The end of the file. A half line stays unread, since the harness still writes it.
			return last
		}
		var l effortLine
		if !bytes.Contains(raw, []byte(record.mark)) || json.Unmarshal(raw, &l) != nil {
			continue
		}
		if effort, ok := record.read(l); ok {
			last = effort
		}
	}
}

// knownEffort is the word when it is an effort some harness takes, else empty.
func knownEffort(word string) string {
	word = strings.ToLower(strings.TrimSpace(word))
	if !slices.Contains(EffortWords, word) {
		return ""
	}
	return word
}

// SplitEffort parts a text like "Opus 5.6 · xhigh" into the model and the effort word at its end.
// A text that ends in no effort word is all model.
func SplitEffort(text string) (model, effort string) {
	i := strings.LastIndex(text, EffortSep)
	if i < 0 {
		return text, ""
	}
	if effort = knownEffort(text[i+len(EffortSep):]); effort == "" {
		return text, ""
	}
	return text[:i], effort
}

// WithEffort is a model text with this effort at its end in place of the one it had.
func WithEffort(text, effort string) string {
	model, _ := SplitEffort(text)
	if effort == "" {
		return model
	}
	return model + EffortSep + effort
}
