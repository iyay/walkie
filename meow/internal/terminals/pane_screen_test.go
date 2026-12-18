package terminals

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Styled screens rebuilt from live captures of 2026-11-03, with the text made up. The escape
// codes are the ones the panes really drew: faint (2) for Claude Code's prompt suggestion and
// for omp's rules and status, grey (38;5;8) for a busy Claude Code prompt.
const (
	esc   = "\x1b["
	faint = esc + "2m"
	reset = esc + "0m"
	grey  = esc + "38;5;8m"
	rule  = "────────────────────────────────────────"
)

func screen(lines ...string) string { return strings.Join(lines, "\r\n") + "\r\n" }

var claudeFooter = []string{rule, "   Opus 5.5  main  533.4k  medium", "  ⏵⏵ bypass permissions on · 1 shell"}

func claudeScreen(above []string, prompt string, below ...string) string {
	lines := append(append([]string{}, above...), rule, prompt)
	if len(below) == 0 {
		below = claudeFooter
	}
	return screen(append(lines, below...)...)
}

func ompScreen(above []string, prompt, status string) string {
	lines := append(append([]string{}, above...), faint+rule+reset, prompt, faint+rule+reset, status)
	return screen(lines...)
}

var (
	claudeDone = []string{"⏺ All set.", "✻ Churned for 15s · done 4:58 PM"}
	ompDone    = []string{faint + "※ recap: the watcher runs again." + reset}
	ompIdle    = " " + faint + "π" + reset + " · " + faint + "◉ DeepSeek" + reset + " · $0.03"
)

// Two idle omp panes, copied from tmux capture-pane -p -e on 2026-11-26. omp drew its own
// suggestion for the next prompt in the true colour 81;89;125, with no faint code.
const (
	sugg     = esc + "38;2;81;89;125m"
	ompRule1 = esc + "38;2;164;228;239m──────────────────────────────────────────────────────────" + esc + "39m" + esc + "48;2;15;16;25m " + esc + "38;2;164;228;239m🍀 FORT: #3 fortuna" + esc + "39m " + esc + "38;2;164;228;239m" + esc + "49m─"
	ompLow1  = esc + "38;2;164;228;239m────────────────────────────────────────────────────────────────────────────────"
	ompStat1 = esc + "39m " + esc + "38;2;81;89;125mπ" + esc + "39m " + esc + "38;5;238m·" + esc + "39m " + esc + "38;2;164;228;239m◉ Muse Spark 1.3 Contributor" + esc + "39m"
	ompRule2 = esc + "38;2;213;157;248m─────────────────────────────────────────────────────────────────────" + esc + "39m" + esc + "48;2;15;16;25m " + esc + "38;2;213;157;248m#4 petra" + esc + "39m " + esc + "38;2;213;157;248m" + esc + "49m─"
	ompLow2  = esc + "38;2;213;157;248m────────────────────────────────────────────────────────────────────────────────"
	ompStat2 = esc + "39m " + esc + "38;2;81;89;125mπ" + esc + "39m " + esc + "38;5;238m·" + esc + "39m " + esc + "38;2;213;157;248m◉ DeepSeek V4.1 Flash 1017" + esc + "39m " + esc + "38;5;238m·" + esc + "39m " + esc + "38;5;205m$0.05" + esc + "39m"
)

// ompLive is the first captured pane with prompt as its prompt line.
func ompLive(prompt string) string {
	return screen("Mau beresin record tmux itu sekalian?", "", ompRule1, prompt, ompLow1, ompStat1)
}

func TestScreenIdleReadsStyledScreens(t *testing.T) {
	cases := []struct {
		name, harness, screen string
		idle                  bool
	}{
		{"Claude Code idle with a faint suggestion", "Claude Code",
			claudeScreen(claudeDone, "❯ "+reset+faint+"lanjut review plan"+reset), true},
		{"Claude Code idle and empty", "Claude Code", claudeScreen(claudeDone, "❯ "+reset), true},
		{"Claude Code with a typed draft", "Claude Code", claudeScreen(claudeDone, "❯ lanjut review plan"), false},
		{"Claude Code busy: grey prompt and spinner", "Claude Code",
			claudeScreen([]string{"⏺ Running the tests", "✽ Shenaniganing… (11m 48s · ↓ 22.9k tokens)"}, reset+grey+"❯ "+reset), false},
		{"Claude Code busy: spinner with a plain prompt", "Claude Code",
			claudeScreen([]string{"✽ Bootstrapping… (11s · ↓ 589 tokens)"}, "❯ "+reset), false},
		{"Claude Code waiting on background agents", "Claude Code",
			claudeScreen([]string{"✻ Waiting for 1 background agent to finish"}, "❯ "+reset+faint+"ok"+reset), false},
		{"Claude Code permission dialog", "Claude Code",
			screen(" Do you want to proceed?", " ❯ 1. Yes", "   2. Yes, and don't ask again", "   3. No"), false},
		{"Claude Code multi-line draft", "Claude Code",
			screen(append(append([]string{}, claudeDone...), rule, "❯ ", "  second line of a draft", rule, "   Opus 5.5")...), false},
		{"a numbered list in the reply above the prompt", "Claude Code",
			claudeScreen([]string{"⏺ Two steps:", "  1. build", "  2. land", "✻ Baked for 3s · done"}, "❯ "+reset), true},
		{"an old spinner far up the scrollback", "Claude Code",
			claudeScreen(append([]string{"✶ Billowing… (19m 30s · ↓ 2k tokens)"}, strings.Split(strings.Repeat("⏺ old output\n", 60), "\n")...), "❯ "+reset), true},
		{"an old background wait followed by a finished turn", "Claude Code",
			claudeScreen([]string{"✻ Waiting for 1 background agent to finish", "⏺ All done.", "✻ Worked for 21s · done 7:07 PM"}, "❯\u00a0"+reset), true},
		{"an old finished turn followed by a running one", "Claude Code",
			claudeScreen([]string{"✻ Worked for 21s · done 7:07 PM", "⏺ Next step", "✽ Pondering… (4s · ↓ 10 tokens)"}, "❯\u00a0"+reset), false},
		{"a grey prompt with no spinner", "Claude Code", claudeScreen(claudeDone, reset+grey+"❯\u00a0"+reset), false},
		{"an empty framed prompt with a choice below it", "Claude Code",
			claudeScreen(claudeDone, "❯\u00a0"+reset, rule, "  1. Approve", "  2. Deny"), false},
		{"tmux joins codes: faint then 0;1 bold is a typed draft", "Claude Code",
			claudeScreen(claudeDone, "❯\u00a0"+faint+"sugg"+esc+"0;1m typed draft"+reset), false},
		{"tmux joins codes: 0;2 faint is a suggestion", "Claude Code",
			claudeScreen(claudeDone, "❯\u00a0"+esc+"0;2mlanjut"+reset), true},
		// On 2026-12-18 a rex capture of an idle Claude Code pane drew the suggestion in grey,
		// not faint. Only a grey run after a prompt sign that is not grey is a suggestion.
		{"Claude Code live in rex: a grey suggestion", "Claude Code",
			claudeScreen(claudeDone, "❯ "+reset+grey+"nyalain lagi vm admin"+reset), true},
		{"Claude Code: a suggestion in grey 90", "Claude Code",
			claudeScreen(claudeDone, "❯ "+reset+esc+"90mlanjut"+reset), true},
		{"tmux joins codes: 0;38;5;8 grey is a suggestion", "Claude Code",
			claudeScreen(claudeDone, "❯ "+esc+"0;38;5;8mlanjut"+reset), true},
		{"Claude Code: typed text, then a grey run", "Claude Code",
			claudeScreen(claudeDone, "❯ fix "+grey+"the build"+reset), false},
		{"Claude Code: a grey run that a reset ends, then typed text", "Claude Code",
			claudeScreen(claudeDone, "❯ "+grey+"lanjut"+reset+" typed"), false},
		{"Claude Code: a grey prompt with a grey run after it", "Claude Code",
			claudeScreen(claudeDone, reset+grey+"❯ lanjut"+reset), false},
		{"Claude Code: a grey run, then white typed text", "Claude Code",
			claudeScreen(claudeDone, "❯\u00a0"+reset+grey+"lanjut"+esc+"37m typed"+reset), false},
		{"Claude Code: a grey run, then bright white typed text", "Claude Code",
			claudeScreen(claudeDone, "❯\u00a0"+reset+grey+"lanjut"+esc+"97m typed"+reset), false},
		{"omp live: the words in grey 38;5;8 are typed text", "OMP", ompLive("❯ " + grey + "ya beresin" + esc + "39m"), false},
		{"rex draws spaces as cursor moves in a background wait", "Claude Code",
			claudeScreen([]string{"✻" + esc + "1CWaiting" + esc + "1Cfor" + esc + "1C1" + esc + "1Cbackground" + esc + "1Cagent"}, "❯\u00a0"+reset), false},
		{"a bare shell prompt after Ctrl-Z", "Claude Code", screen(esc + "35m❯" + reset + " "), false},
		{"omp idle", "OMP", ompScreen(ompDone, "❯", ompIdle), true},
		{"omp waiting on a background job", "OMP",
			ompScreen(append(ompDone, faint+" ⎋ Waiting for background job bg_18"+reset), "❯", " "+faint+"⠸ 1h"+reset+" · "+faint+"◉ DeepSeek"+reset), false},
		{"omp with a typed draft", "OMP", ompScreen(ompDone, "❯ fix the build", ompIdle), false},
		{"pi reads like omp", "pi", ompScreen(ompDone, "❯", ompIdle), true},
		{"omp live: a suggestion in its dim true colour", "OMP", ompLive(esc + "39m❯ " + sugg + "ya beresin" + esc + "39m"), true},
		{"omp live: a second pane with a suggestion", "OMP",
			screen("Next: kirim order di grup WhatsApp acta.", "", ompRule2, esc+"39m❯ "+sugg+"status 4"+esc+"39m", ompLow2, ompStat2), true},
		{"omp live: a suggestion colour joined after a reset", "OMP", ompLive("❯ " + esc + "0;38;2;81;89;125mya beresin" + reset), true},
		{"omp live: a faint suggestion", "OMP", ompLive("❯ " + faint + "ya beresin" + reset), true},
		{"omp live: the same words in the default colour", "OMP", ompLive(esc + "39m❯ ya beresin"), false},
		{"omp live: the words in another true colour", "OMP", ompLive("❯ " + esc + "38;2;200;200;200mya beresin" + esc + "39m"), false},
		{"omp live: the words in a near true colour", "OMP", ompLive("❯ " + esc + "38;2;81;89;126mya beresin" + esc + "39m"), false},
		{"omp live: the words in table colour 244", "OMP", ompLive("❯ " + esc + "38;5;244mya beresin" + esc + "39m"), false},
		{"omp live: the suggestion colour as a background", "OMP", ompLive("❯ " + esc + "48;2;81;89;125mya beresin" + esc + "49m"), false},
		{"omp live: typed text, then a suggestion run", "OMP", ompLive("❯ ya " + sugg + "beresin" + esc + "39m"), false},
		{"omp live: a suggestion that 39 ends, then typed text", "OMP", ompLive("❯ " + sugg + "ya" + esc + "39m beresin"), false},
		{"omp live: a suggestion that a reset ends, then typed text", "OMP", ompLive("❯ " + sugg + "ya" + reset + " beresin"), false},
		{"omp live: a suggestion that an empty reset ends, then typed text", "OMP", ompLive("❯ " + sugg + "ya" + esc + "m beresin"), false},
		{"omp live: a suggestion that grey 90 ends, then typed text", "OMP", ompLive("❯ " + sugg + "ya" + esc + "90m beresin"), false},
		{"omp live: a suggestion that red 31 ends, then typed text", "OMP", ompLive("❯ " + sugg + "ya" + esc + "31m beresin"), false},
		{"omp live: a suggestion that bright 97 ends, then typed text", "OMP", ompLive("❯ " + sugg + "ya" + esc + "97m beresin"), false},
		{"omp live: a suggestion that a table colour ends, then typed text", "OMP", ompLive("❯ " + sugg + "ya" + esc + "38;5;8m beresin"), false},
		{"omp live: a suggestion that another true colour ends, then typed text", "OMP", ompLive("❯ " + sugg + "ya" + esc + "38;2;1;2;3m beresin"), false},
		{"omp live: a suggestion with bold added stays a suggestion", "OMP", ompLive("❯ " + sugg + esc + "1mya beresin" + reset), true},
		{"a prompt sign in the suggestion colour is no prompt", "Claude Code", claudeScreen(claudeDone, sugg+"❯ "+reset), false},
		{"Claude Code: a grey prompt after a suggestion run is still busy", "Claude Code",
			claudeScreen(claudeDone, sugg+reset+grey+"❯ "+reset), false},
		{"a bare shell prompt under omp", "OMP", screen(esc + "35m❯" + reset + " "), false},
		{"an empty screen", "Claude Code", "", false},
		{"a harness walkie does not type into", "Codex", claudeScreen(claudeDone, "❯ "+reset), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			idle, why := ScreenIdle(tc.harness, tc.screen)
			if idle != tc.idle {
				t.Fatalf("ScreenIdle = %v (%s), want %v", idle, why, tc.idle)
			}
			if !idle && why == "" {
				t.Fatal("a busy answer gives no reason")
			}
		})
	}
}

// A suggestion run is left out of a line's text but stays in its full text, so rules and status
// lines drawn in that colour are still found.
func TestParseScreenLineDropsSuggestionRuns(t *testing.T) {
	cases := []struct{ name, raw, text, full string }{
		{"a live omp prompt", esc + "39m❯ " + sugg + "ya beresin" + esc + "39m", "❯", "❯ ya beresin"},
		{"a faint run", "❯ " + faint + "lanjut" + reset, "❯", "❯ lanjut"},
		{"typed text around a suggestion", "❯ ya " + sugg + "be" + esc + "39mresin", "❯ ya resin", "❯ ya beresin"},
		{"another true colour is text", "❯ " + esc + "38;2;200;200;200mya", "❯ ya", "❯ ya"},
		{"a background in the colour is text", "❯ " + esc + "48;2;81;89;125mya", "❯ ya", "❯ ya"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := ParseScreenLine(tc.raw)
			if l.Text != tc.text || l.Full != tc.full {
				t.Fatalf("ParseScreenLine = text %q full %q, want text %q full %q", l.Text, l.Full, tc.text, tc.full)
			}
		})
	}
}

// ScreenWork answers a narrower question than ScreenIdle: is a turn
// running or waiting on a choice right now. A screen that only cannot take typing, like a
// draft, is not work.
func TestScreenWorkReadsStyledScreens(t *testing.T) {
	spinner := "✽ Pondering… (4s · ↓ 10 tokens)"
	dialog := screen(" Do you want to proceed?", " ❯ 1. Yes", "   2. Yes, and don't ask again", "   3. No")
	cases := []struct {
		name, harness, screen string
		work                  bool
	}{
		{"Claude Code spinner", "Claude Code", claudeScreen([]string{spinner}, "❯ "+reset), true},
		{"Claude Code background wait", "Claude Code",
			claudeScreen([]string{"✻ Waiting for 1 background agent to finish"}, "❯ "+reset), true},
		{"Claude Code grey prompt", "Claude Code", claudeScreen(claudeDone, reset+grey+"❯\u00a0"+reset), true},
		{"Claude Code choice below the prompt", "Claude Code",
			claudeScreen(claudeDone, "❯\u00a0"+reset, rule, "  1. Approve", "  2. Deny"), true},
		{"Claude Code frameless permission dialog", "Claude Code", dialog, true},
		{"Claude Code dialog with the cursor on the last option", "Claude Code",
			screen(" Do you want to proceed?", "   1. Yes", "   2. Yes, and don't ask again", " ❯ 3. No"), true},
		{"Claude Code spinner with typed text after the prompt", "Claude Code",
			claudeScreen([]string{spinner}, "❯ next thing to do"), true},
		{"Claude Code spinner with no frame around the prompt", "Claude Code", screen(spinner, "❯ "), true},
		{"Claude Code spinner with no prompt on screen", "Claude Code", screen("⏺ Running the tests", spinner), true},
		{"Claude Code idle", "Claude Code", claudeScreen(claudeDone, "❯ "+reset), false},
		{"Claude Code typed draft", "Claude Code", claudeScreen(claudeDone, "❯ lanjut review plan"), false},
		{"Claude Code no prompt", "Claude Code", screen("⏺ All set."), false},
		{"Claude Code no frame", "Claude Code", screen(append(append([]string{}, claudeDone...), "❯ ")...), false},
		{"Claude Code old spinner before a finished turn", "Claude Code",
			claudeScreen([]string{spinner, "⏺ All done.", "✻ Worked for 21s · done 7:07 PM"}, "❯ "+reset), false},
		{"Claude Code numbered list in the reply above the prompt", "Claude Code",
			claudeScreen([]string{"⏺ Two steps:", "  1. build", "  2. land", "✻ Baked for 3s · done"}, "❯ "+reset), false},
		{"omp spinner", "OMP",
			ompScreen(ompDone, "❯", " "+faint+"⠸ 1h"+reset+" · "+faint+"◉ DeepSeek"+reset), true},
		{"omp spinner with a typed draft", "OMP",
			ompScreen(ompDone, "❯ fix the build", " "+faint+"⠸ 1h"+reset), true},
		{"omp idle", "OMP", ompScreen(ompDone, "❯", ompIdle), false},
		{"omp no frame", "OMP", screen("❯", ompIdle), false},
		{"pi spinner reads like omp", "pi", ompScreen(ompDone, "❯", " "+faint+"⠸ 3s"+reset), true},
		{"an empty screen", "Claude Code", "", false},
		{"a harness walkie does not read", "Codex", claudeScreen([]string{spinner}, "❯ "+reset), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			work, why := ScreenWork(tc.harness, tc.screen)
			if work != tc.work {
				t.Fatalf("ScreenWork = %v (%s), want %v", work, why, tc.work)
			}
			if why == "" {
				t.Fatal("the answer gives no reason")
			}
		})
	}
}

// The screen is read with its styling, through the pane's own terminal. A terminal walkie cannot
// read, or a read that fails, is busy.
func TestPaneScreenIdleReadsWithStyling(t *testing.T) {
	idle := claudeScreen(claudeDone, "❯ "+reset)
	cases := []struct {
		name string
		pane PaneRecord
		out  string
		err  error
		want bool
		argv string
	}{
		{name: "tmux", pane: PaneRecord{Backend: "tmux", Pane: "%5"}, out: idle, want: true, argv: "tmux -u capture-pane -e -p -t %5"},
		{name: "rex", pane: PaneRecord{Backend: "rex", Pane: "block:b1", Session: "session:s1", Socket: "unix:///tmp/rex.sock", Program: "/bin/rex"}, out: idle, want: true, argv: "capture -s session:s1 -b block:b1 --format=vt"},
		{name: "a failed read", pane: PaneRecord{Backend: "tmux", Pane: "%5"}, err: errors.New("no pane\nexit status 1"), argv: "capture-pane"},
		{name: "herdr is never read", pane: PaneRecord{Backend: "herdr", Pane: "p1"}, out: idle},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			run := func(_ context.Context, argv []string, _ string) (string, error) {
				calls = append(calls, strings.Join(argv, " "))
				return tc.out, tc.err
			}
			got, why := PaneScreenIdle(context.Background(), run, tc.pane, "Claude Code")
			if got != tc.want {
				t.Fatalf("PaneScreenIdle = %v (%s), want %v (calls %q)", got, why, tc.want, calls)
			}
			// The reason goes into a WhatsApp note, so it must stay one line.
			if strings.Contains(why, "\n") {
				t.Fatalf("reason %q spans more than one line", why)
			}
			if tc.argv != "" && (len(calls) != 1 || !strings.Contains(calls[0], tc.argv)) {
				t.Fatalf("calls %q, want one holding %q", calls, tc.argv)
			}
			if tc.argv == "" && len(calls) != 0 {
				t.Fatalf("read a herdr pane: %q", calls)
			}
		})
	}
}
