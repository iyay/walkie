package clienv

import (
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// SkillsFile holds the skills the agent loaded since its last closing answer, one name a line,
// in the order first used.
const SkillsFile = "skills"

// ReadSkills lists the names in a session's skills file, empty when it is missing.
func ReadSkills(d string) []string {
	var names []string
	for _, line := range strings.Split(statedir.SessionFile(d, SkillsFile), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, line)
		}
	}
	return names
}

// TakeSkills removes the names a sent answer carried. A name the hook wrote after the send
// read the file stays, so the next answer still shows it.
func TakeSkills(d string, carried []string) {
	var left []string
	for _, name := range ReadSkills(d) {
		if !slices.Contains(carried, name) {
			left = append(left, name)
		}
	}
	WriteSkills(d, left)
}

// WriteSkills saves the names, one a line. With no names left it writes an empty file.
func WriteSkills(d string, names []string) {
	text := ""
	if len(names) > 0 {
		text = strings.Join(names, "\n") + "\n"
	}
	statedir.WriteFile(filepath.Join(d, SkillsFile), text)
}

// WithSkillsLine ends an answer with a quote of the skills the agent used: a "skills used:"
// line, then the names in backticks. It says which names it carried. When the quote would push
// a text that fits past wire.MaxText, the text goes out bare and the names wait: the agent never
// gets a NOT SENT for words it did not write.
func WithSkillsLine(text, d string) (string, []string) {
	names := ReadSkills(d)
	if len(names) == 0 {
		return text, nil
	}
	// A quote after a blank line keeps the skills apart from the agent's own words on the phone.
	line := "> skills used:\n> `" + strings.Join(names, "`, `") + "`"
	full := line
	if text != "" {
		full = text + "\n\n" + line
	}
	if utf8.RuneCountInString(full) > wire.MaxText {
		return text, nil
	}
	return full, names
}
