package permission

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
)

// permSummaryMax is the longest input summary the prompt message shows, ellipsis included.
const permSummaryMax = 100

// PermPromptText is the WhatsApp message for one prompt. Its first line is the public push,
// so it names no tool and no input. The lines between the tool and the closing say what the
// call will do. The closing says that allow covers this one call only, and before that it
// warns unless every field of the call was shown exactly as it was given.
func PermPromptText(tool string, input json.RawMessage) string {
	return PermPromptTextFor(tool, input, "", "")
}

// PermPromptTextFor is the prompt with a Session line right after the Tool line, when session
// is not empty. A chat shared by many sessions needs it to say which one asks. The line sits
// outside the five lines of the table, so the table and the warning read the same. Such a chat
// takes no swipe-reply answer, so its last line says to type the answer with the prompt's code.
func PermPromptTextFor(tool string, input json.RawMessage, session, code string) string {
	name, exact := harnesskit.PermFlat(tool)
	whole := exact && utf8.RuneCountInString(name) < permSummaryMax
	var b strings.Builder
	b.WriteString("A tool waits for your permission.\n\n- Tool: " + delivery.RerouteSummary(name, permSummaryMax-1) + "\n")
	if session != "" {
		b.WriteString("- Session: " + session + "\n")
	}
	rows := permLines(tool, input)
	for _, l := range rows.lines {
		b.WriteString("- " + l.label + ": " + l.text() + "\n")
	}
	b.WriteString("\n")
	if !whole || !rows.whole() {
		b.WriteString("Part of this call is not shown. Check the terminal before you allow.\n")
	}
	b.WriteString("allow runs this one call only. deny stops it and tells the agent you said no.\n")
	if session != "" {
		fmt.Fprintf(&b, "Type allow %s or deny %s here within 10 minutes.", code, code)
	} else {
		b.WriteString("Swipe-reply allow or deny within 10 minutes.")
	}
	return b.String()
}

// permLine is one "- label: value" line of the prompt. more is the note that says something
// was left out, such as " (+2 lines more)".
type permLine struct {
	label, value, more string
}

// room is how many characters of the value fit beside its note.
func (l permLine) room() int { return permSummaryMax - 1 - utf8.RuneCountInString(l.more) }

// text is the value cut to fit with its note, so the note is never the part that is cut off.
func (l permLine) text() string { return delivery.RerouteSummary(l.value, l.room()) + l.more }

// cut is true when the line leaves out part of the call: a note, or a value that is too long.
func (l permLine) cut() bool {
	return l.more != "" || utf8.RuneCountInString(l.value) > l.room()
}

// permLineMax is the most lines a prompt shows between the tool and the closing.
const permLineMax = 5

// permField is one top-level field of a tool's input, kept in the order it was written.
type permField struct {
	key string
	raw json.RawMessage
}

// permFields reads the top-level fields of a JSON object in order. It says false when the
// input is not one whole, valid object, so half-read input is never shown as fields.
func permFields(input json.RawMessage) ([]permField, bool) {
	dec := json.NewDecoder(bytes.NewReader(input))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	var fields []permField
	for dec.More() {
		keyTok, err := dec.Token()
		key, isKey := keyTok.(string)
		if err != nil || !isKey {
			return nil, false
		}
		var raw json.RawMessage
		if dec.Decode(&raw) != nil {
			return nil, false
		}
		fields = append(fields, permField{key, raw})
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	return fields, true
}

// permValues reads the fields of one input by name.
type permValues []permField

// str is a field that holds text, or "" when it is missing or is not text.
func (v permValues) str(key string) string {
	var s string
	for _, f := range v {
		if f.key == key {
			s = ""
			json.Unmarshal(f.raw, &s)
		}
	}
	return s
}

// raw is a field as it was written, or nil when it is missing.
func (v permValues) raw(key string) json.RawMessage {
	for i := len(v) - 1; i >= 0; i-- {
		if v[i].key == key {
			return v[i].raw
		}
	}
	return nil
}

// permFieldValue is one field's value as text, and whether that text is the field exactly as
// written. A string is as it is, unless it reads like a value of another kind, since the line
// would look the same for both. A list or an object is compact JSON on a single line, and is
// exact only when it was written that way. Null shows as nothing, so it is never exact.
func permFieldValue(raw json.RawMessage) (string, bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, string(bytes.TrimSpace(raw)) != "null" && !harnesskit.PermLooksTyped(s) && harnesskit.PermPlainASCII(s)
	}
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil {
		return string(raw), true
	}
	return compact.String(), compact.String() == string(raw) && harnesskit.PermPlainASCII(compact.String())
}

// permLineList collects the lines of a prompt, and keeps track of whether they show the whole
// call. A value that is empty adds no line, so a missing field is skipped. used holds the
// fields the lines stand for. lossy is set when anything about the call is not on the phone
// exactly as given and no line says so.
type permLineList struct {
	lines []permLine
	used  map[string]bool
	lossy bool
}

// whole is true when no line cut anything and nothing else was left out or changed.
func (l permLineList) whole() bool {
	for _, line := range l.lines {
		if line.cut() {
			return false
		}
	}
	return !l.lossy
}

// use says a field of the input is shown on a line.
func (l *permLineList) use(key string) {
	if l.used == nil {
		l.used = map[string]bool{}
	}
	l.used[key] = true
}

// complete says the call is not whole when a field was left without a line, or when a field
// was written twice, since the first of two is never read.
func (l *permLineList) complete(v permValues) {
	seen := map[string]bool{}
	for _, f := range v {
		l.lossy = l.lossy || seen[f.key] || !l.used[f.key]
		seen[f.key] = true
	}
}

// text reads a field that must be text and counts it as shown. A field of another kind gives
// nothing, and the call is not whole.
func (l *permLineList) text(v permValues, key string) string {
	l.use(key)
	raw := v.raw(key)
	if raw == nil {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil || string(bytes.TrimSpace(raw)) == "null" {
		l.lossy = true
		return ""
	}
	// An empty value gets no line, so the phone says nothing about a field the call holds.
	l.lossy = l.lossy || s == ""
	return s
}

// flag reads a yes-or-no field and counts it as shown. Only a yes needs a line, and a plain
// false hides nothing. Any other value is not a yes or a no, so the call is not whole.
func (l *permLineList) flag(v permValues, key string) bool {
	l.use(key)
	raw := v.raw(key)
	switch {
	case raw == nil:
	case permIsTrue(raw):
		return true
	case string(bytes.TrimSpace(raw)) != "false":
		l.lossy = true
	}
	return false
}

// anyText reads a field of any kind as text and counts it as shown. The call is not whole
// when that text is not the field as written.
func (l *permLineList) anyText(v permValues, key string) string {
	l.use(key)
	raw := v.raw(key)
	if raw == nil {
		return ""
	}
	text, exact := permFieldValue(raw)
	l.lossy = l.lossy || !exact || text == ""
	return text
}

// add puts a line in the list with the value cleaned of hidden characters and on one line.
// The cut itself comes when the line is written, once it is known whether a note follows. A
// label or value that changed on the way, or a label that is too long, makes the call not whole.
// So does WhatsApp formatting in either.
func (l *permLineList) add(label, value string) {
	l.put(label, value, harnesskit.PermFormats(label+value))
}

// addName adds a line whose value is a part of the tool's name, which the Tool line shows too.
// Names are full of underscores, so only formatting at the edge of a word counts.
func (l *permLineList) addName(label, value string) {
	l.put(label, value, harnesskit.PermNameFormats(value))
}

// put adds the line. formatted says whether the phone would draw its text as formatting.
func (l *permLineList) put(label, value string, formatted bool) {
	name, nameExact := harnesskit.PermFlat(label)
	shown, exact := harnesskit.PermFlat(value)
	l.lossy = l.lossy || formatted || !nameExact || !exact ||
		utf8.RuneCountInString(name) > permSummaryMax-1
	if shown != "" {
		l.lines = append(l.lines, permLine{label: delivery.RerouteSummary(name, permSummaryMax-1), value: shown})
	}
}

// note adds a note to the end of the last line, to say what was left out.
func (l *permLineList) note(more string) {
	if n := len(l.lines); n > 0 {
		l.lines[n-1].more = more
	}
}

// addLines adds the first n non-blank lines of text, one prompt line each, and says how many
// more lines there were.
func (l *permLineList) addLines(label, text string, n int) {
	shown, hidden, exact := permFirstLines(text, n)
	l.lossy = l.lossy || !exact
	l.addShown(label, shown, hidden)
}

// addShown adds lines that were picked out of a longer text, and says how many were left.
func (l *permLineList) addShown(label string, shown []string, hidden int) {
	for _, line := range shown {
		l.add(label, line)
	}
	if hidden > 0 {
		l.note(fmt.Sprintf(" (+%d lines more)", hidden))
	}
}

// addFields adds up to room fields as "arg <key>: <value>", so a key can never pass for one
// of the labels walkie writes itself, and says how many fields were left out. A field with
// nothing to show is skipped and not counted, and it has no line, so the call is not whole.
func (l *permLineList) addFields(fields []permField, room int) {
	hidden := 0
	for _, f := range fields {
		value, exact := permFieldValue(f.raw)
		switch {
		case strings.TrimSpace(harnesskit.PermClean(value)) == "":
		case room > 0:
			l.use(f.key)
			l.lossy = l.lossy || !exact || !harnesskit.PermKeyPlain(f.key)
			l.add("arg "+f.key, value)
			room--
		default:
			hidden++
		}
	}
	if hidden > 0 {
		l.note(fmt.Sprintf(" (+%d fields more)", hidden))
	}
}

// permFirstLines is the first n lines of text, with the blank ones left out, and how many
// more such lines there were. The text is cleaned first, so a line of hidden characters is
// blank and takes no room. The last answer is true when cleaning and the left-out blank lines
// changed nothing. A break that ends the text is dropped, so the line lacks it: that is a change.
func permFirstLines(text string, n int) ([]string, int, bool) {
	clean := harnesskit.PermClean(text)
	exact := clean == text && harnesskit.PermPlainASCII(text)
	var out []string
	hidden := 0
	all := strings.Split(clean, "\n")
	if all[len(all)-1] == "" {
		all = all[:len(all)-1]
		exact = exact && clean == ""
	}
	for _, line := range all {
		switch {
		case strings.TrimSpace(line) == "":
			exact = false
		case len(out) < n:
			out = append(out, line)
		default:
			hidden++
		}
	}
	return out, hidden, exact
}

// permLines are the lines between the tool and the closing: the row for the tool, and when a
// row gives nothing, the last row, which shows the input's own fields.
func permLines(tool string, input json.RawMessage) permLineList {
	fields, isObject := permFields(input)
	if isObject {
		if l := permToolLines(tool, permValues(fields)); len(l.lines) > 0 {
			l.complete(permValues(fields))
			return l
		}
	}
	return permOtherLines(fields, input, isObject)
}

// permToolLines is the table row for one tool name, with no line for a missing field. The
// caller checks that every field of the input has a line.
func permToolLines(tool string, v permValues) permLineList {
	var l permLineList
	switch {
	case tool == "Bash":
		permBashLines(&l, v)
	case tool == "Edit":
		permEditLines(&l, v)
	case tool == "MultiEdit":
		l.add("File", l.text(v, "file_path"))
		permEditCountLines(&l, v)
	case tool == "Write":
		l.add("File", l.text(v, "file_path"))
		l.addLines("Content", l.text(v, "content"), 3)
	case tool == "apply_patch":
		permPatchLines(&l, l.text(v, "command"))
	case tool == "WebFetch":
		l.add("URL", l.text(v, "url"))
		l.add("Ask", l.text(v, "prompt"))
	case tool == "WebSearch":
		l.add("Search", l.text(v, "query"))
	case tool == "ExitPlanMode":
		l.addLines("Plan", l.text(v, "plan"), 4)
	case strings.HasPrefix(tool, "mcp__"):
		server, name, _ := strings.Cut(strings.TrimPrefix(tool, "mcp__"), "__")
		l.addName("Server", server)
		l.addName("Tool", name)
		l.addFields(v, permLineMax-len(l.lines))
	case tool == "request_permissions":
		l.add("Reason", l.text(v, "reason"))
		l.add("Asks", l.anyText(v, "permissions"))
	case tool == "write_stdin":
		l.add("Input", l.text(v, "chars"))
	case tool == "Task" || tool == "Agent":
		l.add("What", l.text(v, "description"))
		l.addLines("Prompt", l.text(v, "prompt"), 1)
	}
	return l
}

// permBashLines is the row for a shell command. A call that runs outside the sandbox says so.
func permBashLines(l *permLineList, v permValues) {
	desc := l.text(v, "description")
	if net, ok := strings.CutPrefix(desc, "network-access "); ok {
		// The label replaces the words the agent wrote, so the line is not the description.
		l.lossy = true
		l.add("Network", net)
	} else {
		l.add("What", desc)
	}
	l.add("Command", l.text(v, "command"))
	if l.flag(v, "dangerouslyDisableSandbox") {
		l.add("Sandbox", "off")
	}
}

// permEditLines is the row for a single edit.
func permEditLines(l *permLineList, v permValues) {
	l.add("File", l.text(v, "file_path"))
	l.addLines("Old", l.text(v, "old_string"), 1)
	l.addLines("New", l.text(v, "new_string"), 1)
	if l.flag(v, "replace_all") {
		l.add("All", "every match in the file")
	}
}

// permIsTrue is true for a field that says yes: the JSON value true, or the text "true",
// which Claude Code takes too.
func permIsTrue(raw json.RawMessage) bool {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.EqualFold(strings.TrimSpace(text), "true")
	}
	return string(bytes.TrimSpace(raw)) == "true"
}

// permEditCountLines adds how many edits a MultiEdit makes and the first line of the first.
// It also says when any edit changes every match or deletes text, since the first edit alone
// would hide that. The lines never show an edit whole, so any edit makes the call not whole.
func permEditCountLines(l *permLineList, v permValues) {
	raw := v.raw("edits")
	var edits []json.RawMessage
	if json.Unmarshal(raw, &edits) != nil || edits == nil {
		return
	}
	l.use("edits")
	l.add("Edits", strconv.Itoa(len(edits)))
	if len(edits) > 0 {
		l.lossy = true
		first, _ := permFields(edits[0])
		l.addLines("New", permValues(first).str("new_string"), 1)
	}
	all, deletes := permEditFlags(edits)
	if all {
		l.add("All", "every match in the file")
	}
	switch {
	case deletes == 1:
		l.add("Deletes", "1 edit removes text")
	case deletes > 1:
		l.add("Deletes", fmt.Sprintf("%d edits remove text", deletes))
	}
}

// permEditFlags says whether any edit changes every match, and how many edits remove text. A
// new string that shows nothing, or only space, removes text.
func permEditFlags(edits []json.RawMessage) (all bool, deletes int) {
	for _, edit := range edits {
		fields, isObject := permFields(edit)
		if !isObject {
			continue
		}
		v := permValues(fields)
		all = all || permIsTrue(v.raw("replace_all"))
		if strings.TrimSpace(harnesskit.PermClean(v.str("new_string"))) == "" {
			deletes++
		}
	}
	return all, deletes
}

// permPatchLines adds the files a Codex patch touches, with where each one moves to, and the
// first lines it adds or removes. The lines come from the files in the order the Files line
// lists them, so a line never reads as the content of another file.
func permPatchLines(l *permLineList, patch string) {
	// The lines leave out the markers, the hunk headers and the lines around each change.
	l.lossy = true
	files, loose := permPatchFiles(harnesskit.PermClean(patch))
	names := make([]string, len(files))
	changes := loose
	for i, f := range files {
		names[i] = f.text
		changes = append(changes, f.changes...)
	}
	l.addFiles(names)
	shown := changes[:min(3, len(changes))]
	l.addShown("Change", shown, len(changes)-len(shown))
}

// permPatchFile is one file a patch touches, and the lines it adds or removes. Adds, deletes
// and moves are the risky ones, so they are listed before plain updates.
type permPatchFile struct {
	text    string
	risky   bool
	changes []string
}

// permPatchFiles reads the file markers of a patch. Codex takes a marker with any Unicode
// space before it, so the start of each line is trimmed before it is matched; the path itself
// stays as written. The risky files come first, each group in the order the patch had them.
// The second answer is the changed lines that come before any file marker.
func permPatchFiles(patch string) ([]permPatchFile, []string) {
	var files []permPatchFile
	var loose []string
	for _, line := range strings.Split(patch, "\n") {
		marker := strings.TrimLeftFunc(line, unicode.IsSpace)
		n := len(files)
		if to, ok := strings.CutPrefix(marker, "*** Move to:"); ok {
			// A move shows after its file, since the new place is where the change lands.
			to = strings.TrimSpace(to)
			if n > 0 {
				files[n-1].text += " -> " + to
				files[n-1].risky = true
			} else {
				files = append(files, permPatchFile{text: "-> " + to, risky: true})
			}
		} else if file, ok := permPatchMarker(marker); ok {
			files = append(files, file)
		} else if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") {
			if n > 0 {
				files[n-1].changes = append(files[n-1].changes, line)
			} else {
				loose = append(loose, line)
			}
		}
	}
	return permRiskyFirst(files), loose
}

// permPatchMarker is the file a marker line names, when it is an add, update or delete marker.
func permPatchMarker(marker string) (permPatchFile, bool) {
	for _, m := range []struct {
		prefix string
		risky  bool
	}{{"*** Add File:", true}, {"*** Update File:", false}, {"*** Delete File:", true}} {
		if path, ok := strings.CutPrefix(marker, m.prefix); ok {
			return permPatchFile{text: strings.TrimSpace(path), risky: m.risky}, true
		}
	}
	return permPatchFile{}, false
}

// permRiskyFirst puts the risky files before the plain ones, each group in its own order.
func permRiskyFirst(files []permPatchFile) []permPatchFile {
	out := make([]permPatchFile, 0, len(files))
	for _, f := range files {
		if f.risky {
			out = append(out, f)
		}
	}
	for _, f := range files {
		if !f.risky {
			out = append(out, f)
		}
	}
	return out
}

// addFiles adds the Files line. When the list is longer than a line, it shows the files that
// fit and ends with how many it left out, so a file at the end is never lost without a trace.
func (l *permLineList) addFiles(files []string) {
	shown := permFilesShown(files)
	l.add("Files", strings.Join(files[:shown], ", "))
	if left := len(files) - shown; left > 0 {
		l.note(permFilesMore(left))
	}
}

// permFilesMore is the note that says how many files the line left out.
func permFilesMore(left int) string { return fmt.Sprintf(" (+%d files more)", left) }

// permFilesShown is how many files fit on the Files line with their note, and at least one
// when there are any.
// It stops as soon as the names alone are longer than a line, so a patch with thousands of
// files costs no more than one with a few.
func permFilesShown(files []string) int {
	if len(files) == 0 {
		return 0
	}
	used, fit := 0, 1
	for i, f := range files {
		name, _ := harnesskit.PermFlat(f)
		used += utf8.RuneCountInString(name)
		if i > 0 {
			used += 2 // the comma and space between two names
		}
		if used >= permSummaryMax {
			break
		}
		if i == len(files)-1 {
			return len(files) // all of them fit, so there is no note
		}
		if used+utf8.RuneCountInString(permFilesMore(len(files)-i-1)) < permSummaryMax {
			fit = i + 1
		}
	}
	return fit
}

// permOtherLines is the row for a tool the table does not name, or one whose own row gave
// nothing: its fields as they are, or the whole input when it has none to show. Input that is
// not an object is not whole, however it reads.
func permOtherLines(fields []permField, input json.RawMessage, isObject bool) permLineList {
	var l permLineList
	l.addFields(fields, permLineMax)
	l.complete(permValues(fields))
	if len(l.lines) == 0 {
		l = permLineList{}
		l.add("Input", string(input))
	}
	l.lossy = l.lossy || !isObject
	return l
}
