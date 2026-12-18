package terminals

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"walkie/internal/brief"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// walkie types a command and then Enter into an agent's pane. Whatever the agent shows takes
// it: a draft would be sent with it, a dialog would take a digit or the Enter as a choice, and a
// running turn would be cut into. So walkie reads the screen with its styling first, and types
// only into an idle prompt. The rules below come from live captures (wiki
// pane-screen-reading); anything they do not prove idle is busy.

var (
	sgrCode       = regexp.MustCompile(`\x1b\[([0-9;]*)m`)
	cursorForward = regexp.MustCompile(`\x1b\[(\d*)C`)
	otherCode     = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\r`)
	// A Claude Code turn at work shows "✽ Slithering… (9s · ↓ 510 tokens)"; a finished one says
	// "for 9s · done" instead.
	workingSpinner = regexp.MustCompile(`…\s*\(\d+[smh]`)
	agentsWait     = regexp.MustCompile(`Waiting for \d+ background agent`)
	turnDone       = regexp.MustCompile(`for \d+[smh].* · done`)
	numberedChoice = regexp.MustCompile(`^\s*(❯\s*)?\d+\.\s`)
)

// screenTail is how many non-empty lines from the bottom are read. A capture can hold the whole
// scrollback, and an old spinner far up must not count.
const screenTail = 40

// screenLine is one captured line: its text without faint or suggestion runs, its full text,
// whether a prompt sign on it was drawn grey, and its text with grey runs left out too.
type screenLine struct {
	Text, Full string
	greyPrompt bool
	// Claude Code draws its prompt suggestion in grey in some terminals, so its prompt is
	// read from this text.
	noGrey string
}

func ParseScreenLine(raw string) screenLine {
	// rex draws blank cells as cursor moves; they are spaces on screen.
	raw = cursorForward.ReplaceAllStringFunc(raw, func(code string) string {
		n, err := strconv.Atoi(cursorForward.FindStringSubmatch(code)[1])
		if err != nil || n < 1 {
			n = 1
		}
		return strings.Repeat(" ", min(n, 200))
	})
	var text, full, noGrey strings.Builder
	var st sgrState
	greyPrompt := false
	add := func(seg string) {
		full.WriteString(seg)
		if !st.faint && !st.suggestion {
			text.WriteString(seg)
			if !st.grey {
				noGrey.WriteString(seg)
			}
		}
		if st.grey && strings.Contains(seg, "❯") {
			greyPrompt = true
		}
	}
	pos := 0
	for _, m := range sgrCode.FindAllStringSubmatchIndex(raw, -1) {
		add(raw[pos:m[0]])
		st = applySGR(raw[m[2]:m[3]], st)
		pos = m[1]
	}
	add(raw[pos:])
	clean := func(s string) string {
		return strings.TrimRight(strings.ReplaceAll(otherCode.ReplaceAllString(s, ""), "\u00a0", " "), " ")
	}
	return screenLine{Text: clean(text.String()), Full: clean(full.String()), greyPrompt: greyPrompt, noGrey: clean(noGrey.String())}
}

// suggestionColours are the true colours ("r;g;b") a harness draws its own prompt suggestion
// in, instead of faint. omp uses 81;89;125 (wiki pane-screen-reading). Only these count, since
// any other colour may be text the user typed.
var suggestionColours = []string{"81;89;125"}

// sgrState is the style that is on while a line is read: faint, the grey of a busy prompt,
// and a suggestion colour.
type sgrState struct {
	faint, grey, suggestion bool
}

// applySGR applies one style code to the state. tmux joins codes into one, like "0;1" or "0;2",
// so each part counts on its own.
func applySGR(params string, st sgrState) sgrState {
	parts := strings.Split(params, ";")
	for i := 0; i < len(parts); i++ {
		switch parts[i] {
		case "", "0":
			st = sgrState{}
		case "2":
			st.faint = true
		case "22":
			st.faint = false
		case "90":
			st.grey, st.suggestion = true, false
		case "39":
			st.grey, st.suggestion = false, false
		case "30", "31", "32", "33", "34", "35", "36", "37", "91", "92", "93", "94", "95", "96", "97":
			// Any other text colour ends a grey or suggestion run, so typed text after it counts.
			st.grey, st.suggestion = false, false
		case "38":
			// 38;5;n picks a colour from the table, 38;2;r;g;b a true colour. Only table
			// colour 8 is the grey Claude Code draws a busy prompt in.
			if i+2 < len(parts) && parts[i+1] == "5" {
				st.grey, st.suggestion = parts[i+2] == "8", false
				i += 2
			} else if i+4 < len(parts) && parts[i+1] == "2" {
				st.grey = false
				st.suggestion = slices.Contains(suggestionColours, strings.Join(parts[i+2:i+5], ";"))
				i += 4
			}
		case "48":
			// A background colour carries its own numbers, which are not style codes.
			if i+1 < len(parts) && parts[i+1] == "5" {
				i += 2
			} else if i+1 < len(parts) && parts[i+1] == "2" {
				i += 4
			}
		}
	}
	return st
}

func isRule(l screenLine) bool { return strings.HasPrefix(strings.TrimSpace(l.Full), "─") }

// afterPrompt is the text after the prompt sign, without faint or suggestion runs. Such text
// there is a suggestion the agent drew, not something the user typed. Claude Code may draw its
// suggestion grey, so for it grey runs are left out too. A grey sign then leaves no text here,
// and ScreenIdle still calls that prompt busy, since a grey sign means a turn runs.
func afterPrompt(l screenLine, harness string) string {
	text := l.Text
	if harness == "Claude Code" {
		text = l.noGrey
	}
	_, rest, _ := strings.Cut(text, "❯")
	return strings.TrimSpace(rest)
}

// ScreenTailLines is the non-empty lines of a styled capture, newest screenTail of them.
func ScreenTailLines(vt string) []screenLine {
	var lines []screenLine
	for _, raw := range strings.Split(vt, "\n") {
		if l := ParseScreenLine(raw); strings.TrimSpace(l.Full) != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > screenTail {
		lines = lines[len(lines)-screenTail:]
	}
	return lines
}

// lastPrompt is the index of the newest line that starts with the prompt sign, or -1.
func lastPrompt(lines []screenLine) int {
	prompt := -1
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l.Text), "❯") {
			prompt = i
		}
	}
	return prompt
}

// claudeTurnRuns says whether a Claude Code spinner or background wait shows at or above line
// from, newer than the last finished turn. Only the newest status line counts: an old spinner
// or wait higher up was followed by a finished turn ("Worked for 21s · done").
func claudeTurnRuns(lines []screenLine, from int) bool {
	for i := from; i >= 0; i-- {
		l := lines[i].Full
		if turnDone.MatchString(l) {
			return false
		}
		if workingSpinner.MatchString(l) || agentsWait.MatchString(l) {
			return true
		}
	}
	return false
}

// ompSpinner says whether an omp or pi status line starts with a braille spinner.
func ompSpinner(l screenLine) bool {
	status := []rune(strings.TrimSpace(l.Full))
	return len(status) > 0 && status[0] >= 0x2800 && status[0] <= 0x28ff
}

// choiceOpen says whether a numbered choice shows on the prompt line itself, like the selection
// cursor of a permission dialog, or below it.
func choiceOpen(lines []screenLine, prompt int) bool {
	for _, l := range lines[prompt:] {
		if numberedChoice.MatchString(l.Text) {
			return true
		}
	}
	return false
}

// ScreenIdle says whether a styled capture of harness's pane shows an idle prompt that typed
// text can safely go into, and why not when it does not.
func ScreenIdle(harness, vt string) (bool, string) {
	lines := ScreenTailLines(vt)
	prompt := lastPrompt(lines)
	if prompt < 0 {
		return false, "no prompt on screen"
	}
	rule := func(i int) bool { return i >= 0 && i < len(lines) && isRule(lines[i]) }
	p := lines[prompt]
	if afterPrompt(p, harness) != "" {
		return false, "text after the prompt"
	}
	switch harness {
	case "Claude Code":
		if !rule(prompt-1) || !rule(prompt+1) {
			return false, "no Claude Code frame around the prompt"
		}
		if p.greyPrompt {
			return false, "the prompt is grey, so a turn runs"
		}
		if claudeTurnRuns(lines, prompt-1) {
			return false, "a turn is at work"
		}
	case "OMP", "pi":
		if !rule(prompt+1) || prompt+2 >= len(lines) {
			return false, "no omp frame under the prompt"
		}
		if ompSpinner(lines[prompt+2]) {
			return false, "the status line shows a spinner, so a turn runs"
		}
	default:
		return false, "walkie does not type into " + harness
	}
	if choiceOpen(lines, prompt+1) {
		return false, "a choice is open below the prompt"
	}
	return true, ""
}

// ChoiceWaiting is the reason ScreenWork gives for a choice on screen. A steer reads it,
// since an Esc would dismiss that choice.
const ChoiceWaiting = "a choice is waiting for an answer"

// ScreenWork says whether a styled capture of harness's pane shows a turn at work or a choice
// waiting for an answer, with the reason. It is narrower than ScreenIdle: a draft, a missing
// prompt or a missing frame stops typing but is not work. A work sign wins over all of those,
// since a running turn can sit under typed-ahead text or a half-drawn frame.
func ScreenWork(harness, vt string) (bool, string) {
	if harness != "Claude Code" && harness != "OMP" && harness != "pi" {
		return false, "walkie does not read " + harness + " screens"
	}
	lines := ScreenTailLines(vt)
	prompt := lastPrompt(lines)
	if harness == "Claude Code" {
		if prompt >= 0 && lines[prompt].greyPrompt {
			return true, "the prompt is grey, so a turn runs"
		}
		if claudeTurnRuns(lines, len(lines)-1) {
			return true, "a turn is at work"
		}
	} else {
		// With no prompt, the whole tail is read: omp may be redrawing its frame.
		for _, l := range lines[max(prompt, 0):] {
			if ompSpinner(l) {
				return true, "the status line shows a spinner, so a turn runs"
			}
		}
	}
	if prompt >= 0 && choiceOpen(lines, prompt) {
		return true, ChoiceWaiting
	}
	return false, "no sign of work on screen"
}

// PaneCapture reads pane's screen with its styling through its own terminal. herdr cannot be
// read yet.
func PaneCapture(ctx context.Context, run TermRun, pane PaneRecord) (string, error) {
	switch pane.Backend {
	case "tmux":
		return TmuxResult(ctx, run, pane.Socket, "", "capture-pane", "-e", "-p", "-t", pane.Pane)
	case "rex":
		t := &RexTerm{Run: run}
		place := workspaces.TerminalPlace{Backend: "rex", Container: pane.Session, Socket: pane.Socket, Program: pane.Program}
		return t.Rex(ctx, place, "capture", "-s", pane.Session, "-b", pane.Pane, "--format=vt")
	}
	return "", errors.New("walkie cannot read a " + pane.Backend + " pane")
}

// PaneScreenIdle reads pane's screen and checks it with ScreenIdle. A pane walkie cannot read,
// and a failed read, are busy too.
func PaneScreenIdle(ctx context.Context, run TermRun, pane PaneRecord, harness string) (bool, string) {
	if !PaneReadable(pane) {
		return false, "walkie cannot read a " + pane.Backend + " pane"
	}
	vt, err := PaneCapture(ctx, run, pane)
	if err != nil {
		return false, "the screen could not be read: " + brief.Line(err.Error())
	}
	return ScreenIdle(harness, vt)
}

// PaneWorkOf reads the pane of the session in folder d and says whether its agent is at work,
// with the reason. Only a pane that PaneOwned proves is read, since another pane may hold the
// user's own work. Anything it cannot read is not work. Tests replace it, because a real read
// needs a live terminal.
var PaneWorkOf = func(ctx context.Context, d string) (bool, string) {
	if _, ok := SessionPane(d); !ok {
		return false, "no pane record"
	}
	pane, owned := PaneOwned(ctx, RealTermRun, d)
	if !owned {
		return false, "the pane no longer runs the session's agent"
	}
	if !PaneReadable(pane) {
		return false, "walkie cannot read a " + pane.Backend + " pane"
	}
	vt, err := PaneCapture(ctx, RealTermRun, pane)
	if err != nil {
		return false, "the screen could not be read: " + brief.Line(err.Error())
	}
	return ScreenWork(strings.TrimSpace(statedir.SessionFile(d, "harness")), vt)
}

// PaneReadable says whether walkie can read the pane's screen at all. herdr cannot be read yet.
func PaneReadable(pane PaneRecord) bool {
	return pane.Backend == "tmux" || pane.Backend == "rex"
}
