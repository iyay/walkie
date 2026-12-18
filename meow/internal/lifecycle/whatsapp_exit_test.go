package lifecycle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/orderbook"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

func TestRuns(t *testing.T) {
	var runs Runs
	if runs.Running(1) {
		t.Fatal("Running(1) before any Begin = true, want false")
	}
	for _, step := range []struct {
		name string
		n    int
		end  bool
		want bool
	}{
		{name: "a first exit runs", n: 1, want: true},
		{name: "a second for the same session does not", n: 1, want: false},
		{name: "another session runs", n: 2, want: true},
		{name: "the first session runs again once it is given back", n: 1, end: true, want: true},
	} {
		if step.end {
			runs.End(step.n)
		}
		if got := runs.Begin(step.n); got != step.want {
			t.Fatalf("%s: Begin(%d) = %v, want %v", step.name, step.n, got, step.want)
		}
		if !runs.Running(step.n) {
			t.Fatalf("%s: Running(%d) after Begin = false, want true", step.name, step.n)
		}
	}
	runs.End(1)
	if runs.Running(1) {
		t.Fatal("Running(1) after End = true, want false")
	}
}

// noTerminal makes every terminal call fail, so no test reads or starts a real terminal.
func noTerminal(t *testing.T) {
	t.Helper()
	old := terminals.RealTermRun
	terminals.RealTermRun = func(context.Context, []string, string) (string, error) {
		return "", errors.New("no terminal in tests")
	}
	t.Cleanup(func() { terminals.RealTermRun = old })
}

// exitSessionDir is session 3's folder in a fresh state folder, with the given files.
func exitSessionDir(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	d := statedir.SessionDir(dir, 3)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(d, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, d
}

// PlanExit keeps the agent running whenever walkie cannot prove the end is safe. The paths
// past a readable terminal need a real pane and process, so they have no test here.
func TestPlanExitKeepsTheAgentWhenItCannotProve(t *testing.T) {
	noTerminal(t)
	for _, tc := range []struct {
		name  string
		files map[string]string
		why   string
	}{
		{"no harness on record", nil, "walkie does not end  from WhatsApp"},
		{"a harness walkie never ends", map[string]string{"harness": "Codex"}, "walkie does not end Codex from WhatsApp"},
		{"a desktop app it cannot read", map[string]string{"harness": "Claude Code", "native-app": "{"}, "it runs in its desktop app"},
		{"a terminal it cannot read", map[string]string{"harness": "Claude Code"}, "walkie cannot read its terminal"},
	} {
		_, d := exitSessionDir(t, tc.files)
		plan, busy := PlanExit(d)
		if busy != "" || plan.End || plan.Idle || plan.Why != tc.why {
			t.Fatalf("%s: plan %+v, busy %q; want why %q", tc.name, plan, busy, tc.why)
		}
		if plan.Before() != plan.Finish() || !strings.Contains(plan.Finish(), "keeps running") {
			t.Fatalf("%s: before %q, finish %q", tc.name, plan.Before(), plan.Finish())
		}
	}
}

// AnnouncementExitCheck refuses while the dispatcher works, and otherwise hands back its plan.
func TestAnnouncementExitCheckRefusesABusyDispatcher(t *testing.T) {
	noTerminal(t)
	dir, _ := exitSessionDir(t, map[string]string{"harness": "Codex", workspaces.File: "w1"})
	var orders orderbook.OrderBook
	q := queue.NewQueues()
	ws := workspaces.Workspace{ID: "w1"}
	plan, refusal := AnnouncementExitCheck(dir, &orders, q, 3, ws)
	if refusal != "" || plan.Why != "walkie does not end Codex from WhatsApp" {
		t.Fatalf("an idle dispatcher: plan %+v, refusal %q", plan, refusal)
	}
	if err := orderbook.WriteOrders(dir, 3, []orderbook.OpenOrder{{ID: "O1"}}); err != nil {
		t.Fatal(err)
	}
	// An open order with a screen walkie cannot check says so, not that the agent works.
	plan, refusal = AnnouncementExitCheck(dir, &orders, q, 3, ws)
	want := "exit: 1 order is still open, and walkie cannot see whether the agent is idle (walkie does not end Codex from WhatsApp). Send /exit again once the agent closed its orders."
	if refusal != want || plan != (ExitPlan{}) {
		t.Fatalf("a dispatcher with an open order: plan %+v, refusal %q, want %q", plan, refusal, want)
	}
	if !strings.HasPrefix(BusyNote("close"), "close: ") {
		t.Fatalf("BusyNote names no word: %q", BusyNote("close"))
	}
}
