package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/harnesskit"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// compactRig is a Claude Code session with a live tmux pane, from the /new rig, with short
// compact waits so a test runs fast.
func compactRig(t *testing.T) *newCatch {
	t.Helper()
	nc := newCatchFixture(t)
	oldWait, oldPoll, oldDone := compactIdleWait, harnesskit.CompactPoll, harnesskit.CompactDoneWait
	compactIdleWait, harnesskit.CompactPoll, harnesskit.CompactDoneWait = 50*time.Millisecond, 5*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() {
		compactIdleWait, harnesskit.CompactPoll, harnesskit.CompactDoneWait = oldWait, oldPoll, oldDone
	})
	return nc
}

// walkieReplies is every note walkie sent to the group.
func walkieReplies(nc *newCatch) []string { return nc.wa.sentLines() }

// typedTexts is the text typed into the pane, without the Enter presses.
func typedTexts(nc *newCatch) []string {
	var out []string
	for _, argv := range nc.typed {
		if last := argv[len(argv)-1]; last != "Enter" {
			out = append(out, last)
		}
	}
	return out
}

func TestCompact(t *testing.T) {
	busy := claudeScreen([]string{"✽ Bootstrapping… (11s · ↓ 589 tokens)"}, reset+grey+"❯ "+reset)
	cases := []struct {
		name      string
		text      string
		busyReads int // how many screen reads show a running turn before the prompt is idle
		harness   string
		pane      string
		noOwner   bool
		paused    bool
		typed     []string
		replies   []string
	}{
		{name: "an idle pane is typed into at once", text: "/compact", typed: []string{"/compact"}},
		{name: "instructions go along on one line", text: "/Compact keep the plan\nand the bug list",
			typed: []string{"/compact keep the plan and the bug list"}},
		{name: "a busy pane is typed into once it is idle", text: "/compact", busyReads: 3,
			typed: []string{"/compact"}, replies: []string{"Waiting for the agent to be idle to compact"}},
		{name: "a pane busy past the limit gets nothing", text: "/compact", busyReads: 1 << 30,
			replies: []string{"Waiting for the agent to be idle to compact", "/compact canceled: the agent is still busy"}},
		{name: "a paused session still compacts", text: "/compact", paused: true, typed: []string{"/compact"}},
		{name: "a pane the agent does not own is refused", text: "/compact", noOwner: true,
			replies: []string{"/compact: the agent does not seem to run in its pane; type /compact in its terminal."}},
		{name: "a herdr pane is refused", text: "/compact", pane: `{"backend":"herdr","pane":"p1"}`,
			replies: []string{"/compact: walkie cannot read a herdr pane; type /compact in its terminal."}},
		{name: "another harness is refused", text: "/compact", harness: "Codex",
			replies: []string{"/compact: not yet for Codex"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nc := compactRig(t)
			d := filepath.Join(nc.dir, "sessions", "1")
			if tc.harness != "" {
				statedir.WriteFile(filepath.Join(d, "harness"), tc.harness+"\n")
			}
			if tc.noOwner {
				os.Remove(filepath.Join(d, "harness-pid"))
			}
			if tc.paused {
				statedir.WriteFile(filepath.Join(d, "stop"), "")
			}
			if tc.pane != "" {
				statedir.WriteFile(filepath.Join(d, "pane"), tc.pane+"\n")
				old := terminals.RealTermRun
				terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
					if len(argv) > 2 && argv[0] == "herdr" && argv[2] == "process-info" {
						return `{"result":{"process_info":{"foreground_processes":[{"pid":9800002}]}}}`, nil
					}
					return old(ctx, argv, dir)
				}
				t.Cleanup(func() { terminals.RealTermRun = old })
			}
			if tc.busyReads > 0 {
				reads := 0
				old := terminals.RealTermRun
				terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
					if len(argv) > 2 && argv[1] == "-u" && argv[2] == "capture-pane" {
						reads++
						if reads <= tc.busyReads {
							return busy, nil
						}
					}
					return old(ctx, argv, dir)
				}
				t.Cleanup(func() { terminals.RealTermRun = old })
			}
			nc.send(tc.text)
			if got := typedTexts(nc); strings.Join(got, "|") != strings.Join(tc.typed, "|") {
				t.Fatalf("typed %q, want %q", got, tc.typed)
			}
			got := walkieReplies(nc)
			for _, want := range tc.replies {
				if !strings.Contains(strings.Join(got, "\n"), want) {
					t.Fatalf("replies %q, want %q", got, want)
				}
			}
			if len(readQueue(t, nc.dir, 1)) != 0 {
				t.Fatalf("/compact was queued for the agent")
			}
		})
	}
}

// A second /compact while the first waits for an idle pane types nothing more and says so.
func TestCompactWhileOneWaits(t *testing.T) {
	nc := compactRig(t)
	d := filepath.Join(nc.dir, "sessions", "1")
	if !startCompactWait(d) {
		t.Fatal("the first wait did not start")
	}
	defer endCompactWait(d)
	nc.send("/compact")
	if got := typedTexts(nc); len(got) != 0 {
		t.Fatalf("typed %q while a compact waits", got)
	}
	if got := walkieReplies(nc); len(got) != 1 || !strings.Contains(got[0], "Already waiting; compact runs once the agent is idle") {
		t.Fatalf("replies %q", got)
	}
}

// Text that only starts like /compact is an order for the agent.
func TestCompactWordNeedsItsOwnWord(t *testing.T) {
	for _, text := range []string{"/compactly", "compact", "please /compact"} {
		nc := compactRig(t)
		nc.send(text)
		if len(typedTexts(nc)) != 0 || len(walkieReplies(nc)) != 0 {
			t.Fatalf("%q was caught: typed %q replies %q", text, typedTexts(nc), walkieReplies(nc))
		}
	}
}

// After typing, /compact says when Claude Code wrote a new compact boundary, with the size before
// it. An old boundary, a missing one or a broken transcript never reads as done.
func TestCompactDone(t *testing.T) {
	cases := []struct {
		name   string
		before []string // transcript lines before /compact is typed
		after  []string // lines Claude Code writes once the Enter goes in
		reply  string
	}{
		{name: "a new boundary", before: []string{usageLine(1000, 0, 0)},
			after: []string{boundaryLine("2026-12-04T10:00:00Z", 380000)}, reply: "Compact done; it was 380k"},
		{name: "only an old boundary", before: []string{boundaryLine("2026-12-01T10:00:00Z", 250000), usageLine(1000, 0, 0)},
			reply: "Typed /compact; no result seen in 5 minutes"},
		{name: "no boundary", before: []string{usageLine(1000, 0, 0)}, after: []string{usageLine(2000, 0, 0)},
			reply: "Typed /compact; no result seen in 5 minutes"},
		{name: "a broken transcript", reply: "Typed /compact; no result seen in 5 minutes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nc := compactRig(t)
			project := filepath.Join(os.Getenv("HOME"), ".claude", "projects", "-Users-x-proj")
			if err := os.MkdirAll(project, 0o700); err != nil {
				t.Fatal(err)
			}
			transcript := filepath.Join(project, "old.jsonl")
			if tc.before != nil {
				writeLines(t, transcript, tc.before...)
			}
			old := terminals.RealTermRun
			terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
				out, err := old(ctx, argv, dir)
				if argv[len(argv)-1] == "Enter" && tc.after != nil {
					writeLines(t, transcript, tc.after...)
				}
				return out, err
			}
			t.Cleanup(func() { terminals.RealTermRun = old })
			nc.send("/compact")
			got := walkieReplies(nc)
			if len(got) != 1 || !strings.Contains(got[0], tc.reply) {
				t.Fatalf("replies %q, want one %q", got, tc.reply)
			}
		})
	}
}
