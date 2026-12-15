package installer

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
)

// The wizard's look follows acta's installer: bold titles and questions with their step
// numbers and choices in blue, dim facts, red warnings and errors, and a blue line when it
// is done. These are the terminal's own colors, so its
// theme decides the real shade on a light or a dark background.
const (
	sgrDim  = "90"
	sgrBlue = "34"
	SgrRed  = "31"
)

// stepNumber is the "1." or "  1 " a title or question starts with, and choiceGroup is the "[Y/n]" or
// "(new/later)" it ends with, with the question mark that may follow. Both get the accent,
// the way acta keeps one blue mark on every screen. Only a "[1]" may also have a colon after
// it: a "(...)" before a colon is a note, not a list of choices.
var (
	stepNumber  = regexp.MustCompile(`^(?:\d+\.| *\d+ )`)
	choiceGroup = regexp.MustCompile(`(?:(\[[^\]]*\])([?:]?)|(\([^)]*\))(\??))$`)
)

// style wraps text in one color code, or leaves it as it is when Color is off.
func (w *Wizard) style(sgr, text string) string {
	if !w.Color {
		return text
	}
	return "\x1b[" + sgr + "m" + text + "\x1b[0m"
}

// title prints a step title on its own line.
func (w *Wizard) title(text string) {
	fmt.Fprintln(w.Out, w.heading(text))
}

// heading styles a title or question: the step number and the choices in the accent, the
// rest bold. Each piece gets its own code, since one reset in the middle would end the bold.
func (w *Wizard) heading(text string) string {
	if !w.Color {
		return text
	}
	var b strings.Builder
	piece := func(sgr, part string) {
		if part != "" {
			b.WriteString(w.style(sgr, part))
		}
	}
	number := stepNumber.FindString(text)
	piece(SgrAccent, number)
	rest := text[len(number):]
	if m := choiceGroup.FindStringSubmatchIndex(rest); m != nil {
		// The square or the round form matched; the other pair of groups is -1.
		group, mark := m[2:4], m[4:6]
		if group[0] < 0 {
			group, mark = m[6:8], m[8:10]
		}
		piece(SgrBold, rest[:m[0]])
		piece(SgrAccent, rest[group[0]:group[1]])
		piece(SgrBold, rest[mark[0]:mark[1]])
	} else {
		piece(SgrBold, rest)
	}
	return b.String()
}

// fact prints something the wizard found or will do, dim so the questions stand out.
func (w *Wizard) fact(format string, a ...any) {
	fmt.Fprintln(w.Out, w.style(sgrDim, fmt.Sprintf(format, a...)))
}

// warn prints a choice the wizard had to change, so the user sees it was not taken.
func (w *Wizard) warn(text string) {
	// The same typo twice is one reason, so the next screen shows it once.
	if !slices.Contains(w.notes, text) {
		w.notes = append(w.notes, text)
	}
	fmt.Fprintln(w.Out, w.style(SgrRed, Indent+"▲ "+text))
}

// prompt prints a question and leaves the cursor one space after it, so the answer is typed
// on the same line. Blank lines in front stay outside the bold.
func (w *Wizard) prompt(question string) {
	text := strings.TrimLeft(question, "\n")
	fmt.Fprint(w.Out, question[:len(question)-len(text)], w.heading(text), " ")
}

// LineWidth is the widest line the wizard writes, so a normal terminal never wraps it.
const LineWidth = 80

// markColumn is where a done or failed mark sits, so a run of result lines reads as one
// block. The mark goes at the end of the line, never the start.
const markColumn = 58

// ClearScreen moves to the top and clears what is on screen. It never clears the
// scrollback (that would be 3J), so the user can still scroll up to what they answered.
const ClearScreen = "\x1b[H\x1b[2J"

// homePath prints a path under the home folder as ~/..., since the full path is long and
// says nothing the user does not know. A folder that only shares the prefix keeps its path.
func (w *Wizard) homePath(p string) string {
	if w.Home == "" {
		return p
	}
	if p == w.Home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(p, w.Home+string(os.PathSeparator)); ok {
		return "~/" + rest
	}
	return p
}

// ellipsize shortens text to n characters, ending in … when it had to cut.
func ellipsize(text string, n int) string {
	r := []rune(text)
	if len(r) <= n {
		return text
	}
	if n < 1 {
		return ""
	}
	return string(r[:n-1]) + "…"
}

// MarkLine pads text so mark lands in markColumn. Text too long for that is cut with …, so
// the mark never moves and the line never passes LineWidth.
func MarkLine(text, mark string) string {
	text = ellipsize(text, markColumn-1)
	return text + strings.Repeat(" ", markColumn-len([]rune(text))) + mark
}

// stepDone records the one line a finished step shrinks to. A piped run prints it now; on a
// terminal the next step's screen shows it, under the header.
func (w *Wizard) stepDone(n int, name, value string) {
	line := MarkLine(fmt.Sprintf("  %d  %-14s %s", n, name, value), "✓")
	w.done = append(w.done, line)
	if !w.Screen {
		// A piped answer is not echoed, so the line starts fresh after the question.
		fmt.Fprintln(w.Out)
		fmt.Fprintln(w.Out, w.style(sgrDim, line))
	}
}

// startStep gives the next step a clean screen on a terminal: the header, then one line for
// each step already answered. A piped run keeps everything in one stream and clears nothing.
func (w *Wizard) startStep() {
	// The warnings belong to the step just answered, so the next step starts without them.
	notes := w.notes
	w.notes = nil
	if !w.Screen {
		return
	}
	fmt.Fprint(w.Out, ClearScreen)
	w.title(w.header)
	fmt.Fprintln(w.Out)
	for _, line := range w.done {
		fmt.Fprintln(w.Out, w.style(sgrDim, line))
	}
	for _, note := range notes {
		fmt.Fprintln(w.Out, w.style(SgrRed, Indent+"▲ "+note))
	}
}

// Indent is where a step's body starts, so it lines up under the step name.
const Indent = "     "

// stepTitle starts a step: a blank line, then its number and name.
func (w *Wizard) stepTitle(n int, name string) {
	fmt.Fprintln(w.Out)
	w.title(fmt.Sprintf("  %d  %s", n, name))
}

// say prints one line of a step's body.
func (w *Wizard) say(text string) {
	fmt.Fprintln(w.Out, Indent+text)
}

// row prints a fact as a label and its value, in two columns.
func (w *Wizard) row(label, value string) {
	w.fact("%s%-15s %s", Indent, label, value)
}

// group starts one block of the review, such as Install or This computer.
func (w *Wizard) group(name string) {
	// Bold only: the accent color marks choices, and a heading's note is not one.
	fmt.Fprintln(w.Out, w.style(SgrBold, Indent+name))
}

// field prints a review row: the label and the value in two columns. A long value wraps
// under itself, so no line passes LineWidth and the labels stay in one column.
func (w *Wizard) field(label, value string) {
	pad := Indent + "  " + fmt.Sprintf("%-15s ", label)
	for i, line := range wrapWords(value, LineWidth-len(pad)) {
		if i > 0 {
			pad = strings.Repeat(" ", len(pad))
		}
		w.fact("%s%s", pad, line)
	}
}

// wrapWords breaks text into lines of at most width characters at spaces. A single word
// longer than width keeps its own line, since a command or a path must not be cut.
func wrapWords(text string, width int) []string {
	// A value that fits keeps its own spacing, such as the columns in a settings row.
	if len([]rune(text)) <= width {
		return []string{text}
	}
	var lines []string
	line := ""
	for _, word := range strings.Fields(text) {
		switch {
		case line == "":
			line = word
		case len([]rune(line))+1+len([]rune(word)) <= width:
			line += " " + word
		default:
			lines = append(lines, line)
			line = word
		}
	}
	return append(lines, line)
}

// ResultColumn is where a result's detail and its reason start, under the value column.
const ResultColumn = 18

// result prints one finished apply step: its label and detail, with ✓ or ✗ at the end. A
// failure keeps its reason on the lines under it, so the error shows where it happened.
func (w *Wizard) result(label, detail string, err error) {
	line := strings.TrimRight(fmt.Sprintf("    %-13s %s", label, detail), " ")
	if err == nil {
		w.installLine(w.style(sgrDim, MarkLine(line, "✓")))
		return
	}
	w.installLine(w.style(SgrRed, MarkLine(line, "✗")))
	for _, reason := range wrapWords(err.Error(), LineWidth-ResultColumn) {
		w.installLine(w.style(SgrRed, strings.Repeat(" ", ResultColumn)+reason))
	}
}

// installLine prints one Installing row and keeps it while installing, so foldInstalling can
// draw it again.
func (w *Wizard) installLine(line string) {
	fmt.Fprintln(w.Out, line)
	if w.installing {
		w.installed = append(w.installed, line)
	}
}

// foldInstalling clears a guide the user is done with, such as the WhatsApp code or the ntfy
// steps, and draws the screen again with only the rows. The guide stays in the scrollback. A
// piped run clears nothing.
func (w *Wizard) foldInstalling() {
	if !w.Screen {
		return
	}
	fmt.Fprint(w.Out, ClearScreen)
	w.title(w.header)
	fmt.Fprintln(w.Out)
	for _, line := range w.done {
		fmt.Fprintln(w.Out, w.style(sgrDim, line))
	}
	fmt.Fprintln(w.Out)
	w.title("  Installing")
	for _, line := range w.installed {
		fmt.Fprintln(w.Out, line)
	}
}

// detail adds one more line to the result above it, such as where a backup went.
func (w *Wizard) detail(text string) {
	for _, line := range wrapWords(text, LineWidth-ResultColumn) {
		w.installLine(w.style(sgrDim, strings.Repeat(" ", ResultColumn)+line))
	}
}

// numbered prints a list of steps, 1. 2. 3., each wrapped under its own text.
func (w *Wizard) numbered(items []string) {
	for i, item := range items {
		prefix := fmt.Sprintf("    %d. ", i+1)
		// A line break in an item starts a new line under the text, such as one row per agent.
		for k, part := range strings.Split(item, "\n") {
			// A row keeps its own leading spaces, so it can sit indented under the item.
			text := strings.TrimLeft(part, " ")
			lead := part[:len(part)-len(text)]
			for j, line := range wrapWords(text, LineWidth-len(prefix)-len(lead)) {
				if j > 0 || k > 0 {
					prefix = strings.Repeat(" ", len(prefix))
				}
				fmt.Fprintln(w.Out, prefix+lead+line)
			}
		}
	}
}
