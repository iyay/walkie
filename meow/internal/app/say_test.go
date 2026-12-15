package app

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"walkie/internal/cmdline"
	"walkie/internal/delivery"
	"walkie/internal/report"
	"walkie/internal/statedir"
)

// recordsOf reads every file under the session and delivery folders, so a test can see that a
// run changed none of them. These folders hold the open orders, the delivery records and the
// sent ids: everything a WhatsApp answer would settle.
func recordsOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, sub := range []string{"sessions", "delivery"} {
		root := filepath.Join(dir, sub)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if d.IsDir() {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			got[path] = string(data)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return got
}

// A session on WhatsApp gets its answer there, the same way walkie send gives it.
func TestSayOnWhatsAppSendsToTheGroup(t *testing.T) {
	_, wa, dir, group := sendTestSession(t)

	code, out, errOut := runTestCLI(t, dir, "say", "1", "hello there")
	if code != 0 {
		t.Fatalf("say: exit %d (%q %q)", code, out, errOut)
	}
	want := "text " + group + " *Claude Code:*\n\nhello there"
	if len(wa.sent) != 1 || wa.sent[0] != want {
		t.Fatalf("sent %q, want %q", wa.sent, want)
	}
	if !strings.Contains(out, "sent meow ") || strings.Contains(out, "said in the terminal") {
		t.Fatalf("say printed %q", out)
	}
}

// Every flag send takes goes through: --done closes the open order and --ask closes it as a
// question, as they do under send.
func TestSayPassesDoneAndAskThrough(t *testing.T) {
	for _, flag := range []string{"--done", "--ask"} {
		t.Run(flag, func(t *testing.T) {
			s, wa, dir, group := sendTestSession(t)
			// A closing send only closes an order the agent surely read, so the order has a
			// confirmed delivery record, and its thinking mark lands first.
			recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
			reactionsSoon(t, wa, 1)
			clearReactions(wa)
			code, out, errOut := runTestCLI(t, dir, "say", "1", flag, "all set")
			if code != 0 {
				t.Fatalf("say %s: exit %d (%q %q)", flag, code, out, errOut)
			}
			if len(wa.sent) != 1 || wa.sent[0] != "text "+group+" *Claude Code:*\n\nall set" {
				t.Fatalf("sent %q", wa.sent)
			}
			reactionsSoon(t, wa, 2)
			if got := s.orders.Open(s.dir, 1); len(got) != 0 {
				t.Fatalf("%s left the order open: %+v", flag, got)
			}
		})
	}
}

// A bad flag is refused the way send refuses it, and nothing goes out or prints as an answer.
func TestSayRefusesWhatSendRefuses(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	for _, args := range [][]string{{"say", "1", "--nope", "x"}, {"say", "1"}, {"say"}, {"say", "1", ""}} {
		code, out, errOut := runTestCLI(t, dir, args...)
		if code != 2 || out != "" || !strings.Contains(errOut, "usage: walkie") {
			t.Errorf("%q: exit %d out %q err %q, want exit 2, no output, a usage line", args, code, out, errOut)
		}
	}
	if code, _, errOut := runTestCLI(t, dir, "say", "0", "hi"); code != 2 || !strings.Contains(errOut, "not a session number") {
		t.Errorf("say 0: exit %d err %q", code, errOut)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("a refused say sent %q", wa.sent)
	}
}

// A session that is not on WhatsApp gets the text on stdout and one line saying why. Nothing is
// sent and no record changes, since no WhatsApp item was answered.
func TestSayOffWhatsAppPrintsInTheTerminal(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string)
		why   string
	}{
		{"paused", func(t *testing.T, dir string) {
			statedir.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), "")
		}, "paused"},
		{"idle", func(t *testing.T, dir string) {
			statedir.WriteFile(filepath.Join(dir, "sessions", "1", "idle"), "")
		}, "idle"},
		{"no group", func(t *testing.T, dir string) {
			os.Remove(filepath.Join(dir, "sessions", "1", "group"))
		}, "no group"},
		{"daemon off", func(t *testing.T, dir string) {
			statedir.WriteFile(filepath.Join(dir, "meow-off"), "")
		}, "daemon off"},
	}
	for _, flag := range []string{"", "--done", "--ask"} {
		for _, tc := range cases {
			t.Run(tc.name+flag, func(t *testing.T) {
				s, wa, dir, _ := sendTestSession(t)
				recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
				reactionsSoon(t, wa, 1)
				tc.setup(t, dir)
				before := recordsOf(t, dir)

				args := []string{"say", "1", "the answer\nsecond line"}
				if flag != "" {
					args = []string{"say", "1", flag, "the answer\nsecond line"}
				}
				code, out, errOut := runTestCLI(t, dir, args...)
				want := "the answer\nsecond line\nsaid in the terminal: session #1 is not on WhatsApp (" + tc.why + ")\n"
				if code != 0 || out != want || errOut != "" {
					t.Fatalf("exit %d out %q err %q, want exit 0 out %q", code, out, errOut, want)
				}
				if len(wa.sent) != 0 {
					t.Fatalf("sent %q, want nothing", wa.sent)
				}
				after := recordsOf(t, dir)
				if len(after) != len(before) {
					t.Fatalf("the records changed: %d files before, %d after", len(before), len(after))
				}
				for path, data := range before {
					if after[path] != data {
						t.Fatalf("%s changed from %q to %q", path, data, after[path])
					}
				}
				if got := s.orders.Open(s.dir, 1); len(got) != 1 {
					t.Fatalf("the open order was settled: %+v", got)
				}
			})
		}
	}
}

// A session that does not exist is not on WhatsApp: the text still reaches the user.
func TestSayForAMissingSessionPrintsInTheTerminal(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	code, out, _ := runTestCLI(t, dir, "say", "7", "hi")
	want := "hi\nsaid in the terminal: session #7 is not on WhatsApp (no group)\n"
	if code != 0 || out != want || len(wa.sent) != 0 {
		t.Fatalf("exit %d out %q sent %q, want out %q", code, out, wa.sent, want)
	}
}

// The help lists say, and the skill tells agents to answer with it.
func TestSkillAnswersWithSay(t *testing.T) {
	data, err := os.ReadFile("../../../SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	core := strings.Join(strings.Fields(string(data)), " ")
	// The answer line is scoped to WhatsApp: on the terminal the agent answers in plain text.
	for _, want := range []string{"walkie say <n>", "On WhatsApp, answer with `walkie say"} {
		if !strings.Contains(core, want) {
			t.Errorf("SKILL.md lacks %q", want)
		}
	}
	if !helpEntries()["say"] {
		t.Error("the help does not list say")
	}
	if !slices.Contains(report.TelemetryNames["commands"], "say") {
		t.Error("report.TelemetryNames lacks say")
	}
	if !cmdline.TelemetrySpied["say"] {
		t.Error("say output can carry NOT SENT, so telemetry must watch it")
	}
	if got := cmdline.TelemetryErrorKey("say", 1, false, true); got != "send_not_sent" {
		t.Errorf("a say that was NOT SENT counts as %q", got)
	}
}

// Off WhatsApp a file the answer carries is named in the terminal, so the user still learns it.
func TestSayOffWhatsAppNamesTheFile(t *testing.T) {
	for _, flag := range []string{"--doc", "--image", "--review"} {
		t.Run(flag, func(t *testing.T) {
			_, wa, dir, _ := sendTestSession(t)
			statedir.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), "")
			file := filepath.Join(t.TempDir(), "report.png")
			statedir.WriteFile(file, "x")
			code, out, errOut := runTestCLI(t, dir, "say", "1", flag, file, "see file")
			if code != 0 || !strings.Contains(out, "see file") || !strings.Contains(out, file) {
				t.Fatalf("say %s: exit %d out %q err %q, want the text and the file path", flag, code, out, errOut)
			}
			if len(wa.sent) != 0 {
				t.Fatalf("a paused session sent %q", wa.sent)
			}
		})
	}
}
