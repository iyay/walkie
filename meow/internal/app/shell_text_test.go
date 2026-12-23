package app

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"walkie/internal/launcher"
	"walkie/internal/wire"
)

func TestShellWord(t *testing.T) {
	t.Parallel()
	photo := func(context.Context) ([]byte, error) { return nil, nil }
	for _, tc := range []struct {
		name, command string
		m             wire.InMsg
		ok, stop      bool
	}{
		{name: "a command", m: wire.InMsg{Text: "!ls -la"}, command: "ls -la", ok: true},
		{name: "space around it", m: wire.InMsg{Text: "  !ls \n"}, command: "ls", ok: true},
		{name: "several lines", m: wire.InMsg{Text: "!cd /tmp\nls"}, command: "cd /tmp\nls", ok: true},
		{name: "a path", m: wire.InMsg{Text: "!./run.sh"}, command: "./run.sh", ok: true},
		{name: "stop", m: wire.InMsg{Text: "!stop"}, command: "stop", ok: true, stop: true},
		{name: "stop in upper case", m: wire.InMsg{Text: "!STOP"}, command: "STOP", ok: true, stop: true},
		{name: "stop with more words", m: wire.InMsg{Text: "!stop it"}, command: "stop it", ok: true},
		{name: "a space after it", m: wire.InMsg{Text: "! ls"}},
		{name: "a wide space after it", m: wire.InMsg{Text: "!\u00a0ls"}},
		{name: "alone", m: wire.InMsg{Text: "!"}},
		{name: "a shout", m: wire.InMsg{Text: "!!! do not push"}},
		{name: "a surprise", m: wire.InMsg{Text: "!?"}},
		{name: "later in the text", m: wire.InMsg{Text: "run !ls"}},
		{name: "no text", m: wire.InMsg{}},
		{name: "a swipe-reply", m: wire.InMsg{Text: "!ls", Quoted: "A1"}},
		{name: "a forward", m: wire.InMsg{Text: "!ls", Forwarded: true}},
		{name: "a reaction", m: wire.InMsg{Text: "!ls", Kind: "reaction", Target: "A1"}},
		{name: "a photo", m: wire.InMsg{Text: "!ls", Image: photo}},
		{name: "a voice note", m: wire.InMsg{Text: "!ls", Voice: photo}},
		{name: "a file", m: wire.InMsg{Text: "!ls", Attachment: &wire.Attachment{Kind: "document"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command, ok := shellWord(tc.m)
			if command != tc.command || ok != tc.ok || ok && isShellStop(command) != tc.stop {
				t.Fatalf("got %q, %v, stop %v", command, ok, isShellStop(command))
			}
		})
	}
}

func TestShellTyping(t *testing.T) {
	t.Parallel()
	for phone, want := range map[string]string{
		"echo “a b”":              `echo "a b"`,
		"echo ‘a b’":              `echo 'a b'`,
		"git log —oneline":        "git log --oneline",
		"git log –oneline":        "git log --oneline",
		"git checkout — file.go":  "git checkout -- file.go",
		"—version":                "--version",
		"ls\n—x":                  "ls\n--x",
		"echo a—b":                "echo a—b",
		"git log --oneline -n 3":  "git log --oneline -n 3",
		`echo "a" 'b' && ls | wc`: `echo "a" 'b' && ls | wc`,
	} {
		if got := asTyped(phone); got != want {
			t.Errorf("%q became %q, want %q", phone, got, want)
		}
	}
}

func TestShellStopsTheDaemon(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]bool{
		"walkie update":     true,
		"walkie install":    true,
		"walkie login off":  true,
		"walkie daemon off": true,
		"walkie daemon":     true,
		"/Users/x/.local/bin/walkie  update --version 1": true,
		"walkie daemon status":                           false,
		"walkie ls":                                      false,
		"walkie":                                         false,
		"echo walkie update":                             false,
		"walkie-talkie update":                           false,
	} {
		if got := stopsTheDaemon(command); got != want {
			t.Errorf("%q: %v, want %v", command, got, want)
		}
	}
}

func TestShellReply(t *testing.T) {
	t.Parallel()
	lines := func(n int) string { return strings.Repeat("012345678\n", n) }
	for _, tc := range []struct {
		name string
		r    launcher.ShellResult
		ran  string
		want string // the whole reply
		has  []string
		not  []string
	}{
		{name: "exit 0", r: launcher.ShellResult{Output: []byte("a\n\tb\n"), Took: 1234 * time.Millisecond}, want: "*!* exit 0 · 1.2 s\n> ```a```\n> ```\tb```"},
		{name: "another exit code", r: launcher.ShellResult{Output: []byte("no\n"), Exit: 7, Took: 14 * time.Second}, want: "*!* exit 7 · 14 s\n> ```no```"},
		{name: "minutes", r: launcher.ShellResult{Output: []byte("ok"), Took: 4*time.Minute + 5*time.Second}, want: "*!* exit 0 · 4 min 5 s\n> ```ok```"},
		{name: "no output", r: launcher.ShellResult{Output: []byte(" \n\n"), Took: 100 * time.Millisecond}, want: "*!* exit 0 · 0.1 s, no output"},
		{name: "changed by the phone", ran: "git log --oneline", r: launcher.ShellResult{Took: time.Second}, want: "*!* exit 0 · 1.0 s, no output\nran: git log --oneline"},
		{name: "stopped", r: launcher.ShellResult{Output: []byte("half\n"), Exit: 143, Took: 14 * time.Second, Cut: errShellStopped}, want: "*!* stopped after 14 s\n> ```half```"},
		{name: "the limit", r: launcher.ShellResult{Exit: 143, Took: 10 * time.Minute, Cut: context.DeadlineExceeded}, want: "*!* stopped at the 10 minute limit, no output"},
		{name: "color and other codes", r: launcher.ShellResult{Output: []byte("\x1b[1;31mred\x1b[0m \x1b]0;title\x07x\x00\x08y\r\nend")}, want: "*!* exit 0 · 0.0 s\n> ```red xy```\n> ```end```"},
		{name: "a progress line", r: launcher.ShellResult{Output: []byte("10%\r50%\r100%\r\ndone\r")}, want: "*!* exit 0 · 0.0 s\n> ```100%```\n> ```done```"},
		{name: "broken UTF-8", r: launcher.ShellResult{Output: []byte("a\xff\xfeb")}, want: "*!* exit 0 · 0.0 s\n> ```a\ufffdb```"},
		{name: "backticks in it", r: launcher.ShellResult{Output: []byte("```go\nx `y` z\n`x` y\ny `x`\n")}, want: "*!* exit 0 · 0.0 s\n> ```go\n> ```x `y` z```\n> `x` y\n> y `x`"},
		{name: "empty lines and spaces at the end", r: launcher.ShellResult{Output: []byte("a  \n\n \t\n  b\n")}, want: "*!* exit 0 · 0.0 s\n> ```a```\n\n\n> ```  b```"},
		{name: "too long", r: launcher.ShellResult{Output: []byte("first\n" + lines(1000) + "last\n")}, has: []string{" lines before this\n> ```012345678```\n", "\n> ```last```"}, not: []string{"first"}},
		{name: "lines dropped before", r: launcher.ShellResult{Output: []byte("half a line\nlast\n"), Dropped: 41}, want: "*!* exit 0 · 0.0 s\n> … 41 lines before this\n> ```half a line```\n> ```last```"},
		{name: "one line before", r: launcher.ShellResult{Output: []byte("last\n"), Dropped: 1}, want: "*!* exit 0 · 0.0 s\n> … 1 line before this\n> ```last```"},
		{name: "one line over the limit", r: launcher.ShellResult{Output: []byte("first" + strings.Repeat("é", 5000) + "last")}, has: []string{"s\n> ```…é", "élast```"}, not: []string{"first", "before this"}},
		{name: "a line over the limit and a short one", r: launcher.ShellResult{Output: []byte("first" + strings.Repeat("é", 5000) + "\nlast")}, has: []string{"s\n> ```…é", "é```\n> ```last```"}, not: []string{"first"}},
		{name: "a long command", ran: "echo " + strings.Repeat("x", 5000), r: launcher.ShellResult{Output: []byte(lines(1000))}, has: []string{"\nran: echo xxx", "\n> ```012345678```"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := shellReply(tc.r, tc.ran)
			if tc.want != "" && got != tc.want {
				t.Fatalf("got\n%q\nwant\n%q", got, tc.want)
			}
			if n := utf8.RuneCountInString(got); n > wire.MaxText {
				t.Fatalf("%d characters", n)
			}
			for _, s := range tc.has {
				if !strings.Contains(got, s) {
					t.Errorf("no %q in\n%q", s, got)
				}
			}
			for _, s := range tc.not {
				if strings.Contains(got, s) {
					t.Errorf("%q in\n%q", s, got)
				}
			}
		})
	}
}

// The count of lines left out and the lines shown make up the whole output.
func TestShellReplyCountsWhatItLeavesOut(t *testing.T) {
	t.Parallel()
	got := shellReply(launcher.ShellResult{Output: []byte(strings.Repeat("012345678\n", 1000)), Dropped: 5}, "")
	_, rest, _ := strings.Cut(got, "… ")
	count, _, _ := strings.Cut(rest, " ")
	shown := strings.Count(got, "012345678")
	if want := 1005 - shown; count != strconv.Itoa(want) {
		t.Fatalf("it says %s lines are left out and shows %d of 1005", count, shown)
	}
	if shown < 200 {
		t.Fatalf("only %d lines shown, though more fit", shown)
	}
}

func FuzzShellReply(f *testing.F) {
	f.Add([]byte("a\r\n\x1b[31mb\x1b"), 3, 0)
	f.Add([]byte("```\xff"), 0, 1)
	f.Add([]byte(strings.Repeat("é\n\r", 3000)), 9, 2)
	f.Fuzz(func(t *testing.T, output []byte, dropped, exit int) {
		if dropped < 0 {
			dropped = 0
		}
		got := shellReply(launcher.ShellResult{Output: output, Dropped: dropped, Exit: exit}, "")
		if n := utf8.RuneCountInString(got); n > wire.MaxText || !utf8.ValidString(got) {
			t.Fatalf("%d characters, valid %v", n, utf8.ValidString(got))
		}
		if i := strings.IndexFunc(got, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }); i >= 0 {
			t.Fatalf("a control character at %d in %q", i, got)
		}
	})
}
