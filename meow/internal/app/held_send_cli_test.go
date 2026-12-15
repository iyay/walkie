package app

import (
	"os"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/orderbook"
	"walkie/internal/peers"
)

// walkie send marks the session done only when the answer closed its items now. A held
// answer says its ✅ waits for the turn end, and the turn end writes the mark.
func TestSendMarksDoneOnlyWhenTheItemsClosedNow(t *testing.T) {
	for _, tc := range []struct {
		name string
		rig  func(t *testing.T) (*server, *fakeWA, string, string)
		held bool
	}{
		{"held", heldRig, true},
		{"closed now", openTwo, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir, _ := tc.rig(t)
			serveTest(t, s, dir)
			code, out, errOut := runTestCLI(t, dir, "send", "1", "--done", "answer")
			if code != 0 || !strings.Contains(out, "closed 2 orders") {
				t.Fatalf("exit %d out %q (%q)", code, out, errOut)
			}
			if got := strings.Contains(out, "waits for the turn end"); got != tc.held {
				t.Fatalf("out %q, want the hold said %v", out, tc.held)
			}
			mark := statusMark(dir)
			if tc.held && mark != "" || !tc.held && mark != "✅" {
				t.Fatalf("status mark %q after the send", mark)
			}
			if tc.held {
				endTurn(s, os.Getpid())
				if mark := statusMark(dir); mark != "✅" {
					t.Fatalf("status mark %q after the turn end, want ✅", mark)
				}
			}
		})
	}
}

// Answered work that waits for its turn end is still work: the board never shows it quiet.
func TestBoardCountsHeldItemsAsWorking(t *testing.T) {
	dir := t.TempDir()
	c := &clienv.Env{Dir: dir}
	if err := os.MkdirAll(c.SessionDir(1), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := peers.BoardState(c, 1, peers.BoardLine{}); got != "quiet" {
		t.Fatalf("state %q with nothing open or held, want quiet", got)
	}
	held := []orderbook.HeldItem{{OpenOrder: orderbook.OpenOrder{ID: "O1", Chat: "g@g.us", Text: "fix it", Mark: "A1"}, Answer: "A1", AnswerChat: "g@g.us"}}
	if err := orderbook.WriteHeld(dir, 1, held); err != nil {
		t.Fatal(err)
	}
	if got := peers.BoardState(c, 1, peers.BoardLine{}); got != "working" {
		t.Fatalf("state %q with a held item, want working", got)
	}
}
