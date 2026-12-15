package app

import (
	"strings"
	"testing"

	"walkie/internal/chatgroups"
	"walkie/internal/wire"
)

// After a move, the first message in the old group, of any kind, hears once where the session
// went; later ones are dropped quietly, and help, hold and exit never act there.
func TestAMovedGroupAnswersOnce(t *testing.T) {
	for _, first := range []string{"hello", "?", "help", "exit", "hold"} {
		t.Run(first, func(t *testing.T) {
			r := newAttachRig(t)
			r.send(adoptGroup, "attach #4")
			before := len(r.replies(attachOld))
			r.send(attachOld, first)
			r.send(attachOld, "still there?")
			got := r.replies(attachOld)[before:]
			if len(got) != 1 || !strings.Contains(got[0], "#4 ouranos") {
				t.Fatalf("old group heard %q, want one line naming the new group", got)
			}
			if rec, _ := chatgroups.LoadMovedGroup(r.dir, attachOld); !rec.Replied {
				t.Fatalf("record %+v, want replied", rec)
			}
			if q := readQueue(t, r.dir, 4); len(q) != 0 {
				t.Fatalf("queue %+v, want nothing from the old group", q)
			}
		})
	}
}

// A message from someone else in the old group uses up no reply.
func TestAMovedGroupIgnoresOthers(t *testing.T) {
	r := newAttachRig(t)
	r.send(adoptGroup, "attach #4")
	before := len(r.replies(attachOld))
	r.s.onMessage(wire.InMsg{Chat: attachOld, ID: "OTHER1", Text: "hi", Other: true})
	if got := r.replies(attachOld)[before:]; len(got) != 0 {
		t.Fatalf("old group answered someone else: %q", got)
	}
	if rec, _ := chatgroups.LoadMovedGroup(r.dir, attachOld); rec.Replied {
		t.Fatal("someone else used up the one reply")
	}
}
