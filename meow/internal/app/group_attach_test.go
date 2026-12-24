package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

const attachOld = "120363000000000094@g.us"

// attachRig has session 4, named ouranos, live in workspace w with its group attachOld, and a
// phone group adoptGroup in w's community that waits for an agent.
type attachRig struct {
	s   *server
	wa  *fakeWA
	dir string
	d   string
	w   workspaces.Workspace
}

func newAttachRig(t *testing.T) *attachRig {
	t.Helper()
	s, wa, dir, w := adoptRig(t)
	w.Groups = []string{attachOld, adoptGroup}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID}); err != nil {
		t.Fatal(err)
	}
	if err := clienv.SaveGroups(s.dir, map[string]bool{adoptGroup: true, attachOld: true}, ""); err != nil {
		t.Fatal(err)
	}
	liveSession(t, dir, 4, attachOld)
	d := filepath.Join(dir, "sessions", "4")
	statedir.WriteFile(filepath.Join(d, "name"), "ouranos\n")
	statedir.WriteFile(filepath.Join(d, workspaces.File), w.ID+"\n")
	statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(d, "project"), "proj\n")
	// No test here may ever ask WhatsApp for a new group.
	t.Cleanup(func() {
		if wa.makeCount != 0 {
			t.Errorf("a group was made %d times; attach must never make one", wa.makeCount)
		}
	})
	return &attachRig{s: s, wa: wa, dir: dir, d: d, w: w}
}

func (r *attachRig) send(chat, text string) {
	r.s.onMessage(wire.InMsg{Chat: chat, ID: "IN" + strings.ReplaceAll(text, " ", "_"), Text: text})
}

// replies is what walkie said in a chat, sent or still waiting in its outbox.
func (r *attachRig) replies(chat string) []string {
	var out []string
	for _, line := range r.wa.sent {
		if strings.HasPrefix(line, "text "+chat+" ") {
			out = append(out, strings.TrimPrefix(line, "text "+chat+" "))
		}
	}
	queued, _ := r.s.out.Items(chat)
	for _, it := range queued {
		out = append(out, it.Req.Text)
	}
	return out
}

// unchanged says the session still names its old group and the phone group still waits.
func (r *attachRig) unchanged(t *testing.T) {
	t.Helper()
	if got := strings.TrimSpace(statedir.SessionFile(r.d, "group")); got != attachOld {
		t.Fatalf("session group is %q, want it unchanged", got)
	}
	if _, err := chatgroups.LoadPendingGroup(r.dir, adoptGroup); err != nil {
		t.Fatalf("the phone group no longer waits: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "moved-groups")); !os.IsNotExist(err) {
		t.Fatalf("a moved-groups record was written: %v", err)
	}
}

// A target that names no session, or more than one word, is refused with a reason, and the
// harness question is not asked for it.
func TestAttachRefusesABadTarget(t *testing.T) {
	for _, text := range []string{"attach #100", "attach #0x", "attach unknownword", "attach", "attach #4 extra", "attach #9"} {
		t.Run(text, func(t *testing.T) {
			r := newAttachRig(t)
			r.send(adoptGroup, text)
			got := r.replies(adoptGroup)
			if len(got) != 1 || !strings.Contains(got[0], "attach") {
				t.Fatalf("replies %q, want one refusal about attach", got)
			}
			r.unchanged(t)
		})
	}
}

// Each check that fails gives one reply naming the reason and changes nothing.
func TestAttachRefusesEachFailedCheck(t *testing.T) {
	cases := map[string]struct {
		set  func(r *attachRig)
		want string
	}{
		"a claimed group": {func(r *attachRig) {
			chatgroups.SavePendingGroup(r.dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: r.w.ID, Launch: "tok"})
		}, "starting"},
		"a dead group": {func(r *attachRig) {
			chatgroups.SavePendingGroup(r.dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: r.w.ID, Dead: true})
		}, "no agent"},
		"another workspace": {func(r *attachRig) {
			statedir.WriteFile(filepath.Join(r.d, workspaces.File), "ws_ffffffffffffffff\n")
		}, "workspace"},
		"no workspace": {func(r *attachRig) { os.Remove(filepath.Join(r.d, workspaces.File)) }, "workspace"},
		"a busy session": {func(r *attachRig) {
			statedir.WriteFile(filepath.Join(r.d, "queue.jsonl"), `{"id":"Q1","kind":"ORDER","text":"x"}`+"\n")
		}, "busy"},
		"a hold": {func(r *attachRig) {
			os.MkdirAll(filepath.Dir(delivery.HoldPath(r.s.dir, attachOld)), 0o700)
			statedir.WriteFile(delivery.HoldPath(r.s.dir, attachOld), `{"session":4,"active":true,"seen":{}}`)
		}, "hold"},
		"a full outbox": {func(r *attachRig) {
			if _, err := r.s.out.Add(delivery.OutboxItem{ID: "O1", Kind: "text", Req: wire.Request{Cmd: "send", To: attachOld, Text: "later"}}); err != nil {
				panic(err)
			}
		}, "waiting to be sent"},
		"a session that is gone": {func(r *attachRig) {
			// No stop mark: a stopped session keeps its number, so it would not count as gone.
			statedir.WriteFile(filepath.Join(r.d, "seen"), "1")
			ended := exec.Command("true")
			if err := ended.Run(); err != nil {
				panic(err)
			}
			statedir.WriteFile(filepath.Join(r.d, "harness-id"), "ended-session\n")
			statedir.WriteFile(filepath.Join(r.d, "owner"), fmt.Sprintf(`{"pid":%d,"start":987654321}`, ended.Process.Pid))
		}, "not running"},
		"a dispatcher":     {func(r *attachRig) { statedir.WriteFile(filepath.Join(r.d, statedir.RoleFile), "dispatcher\n") }, "cannot move"},
		"the Announcement": {func(r *attachRig) { statedir.WriteFile(filepath.Join(r.d, "group"), r.w.Announcement+"\n") }, "cannot move"},
		"no group":         {func(r *attachRig) { os.Remove(filepath.Join(r.d, "group")) }, "cannot move"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newAttachRig(t)
			// The owner check reads Claude's list of live sessions, so it gets an empty one here
			// and not the one of the machine that runs the test.
			claude := t.TempDir()
			if err := os.MkdirAll(filepath.Join(claude, "sessions"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CLAUDE_CONFIG_DIR", claude)
			c.set(r)
			before := strings.TrimSpace(statedir.SessionFile(r.d, "group"))
			r.send(adoptGroup, "attach #4")
			got := r.replies(adoptGroup)
			if len(got) != 1 || !strings.Contains(got[0], c.want) {
				t.Fatalf("replies %q, want one naming %q", got, c.want)
			}
			// Some rows start off attachOld, so only the group they started with is checked.
			if before != attachOld {
				if after := strings.TrimSpace(statedir.SessionFile(r.d, "group")); after != before {
					t.Fatalf("group became %q", after)
				}
				return
			}
			r.unchanged(t)
		})
	}
}

// Any other text in a waiting group still goes to the harness choice, and a message from
// someone else is never read as attach.
func TestAttachLeavesOtherTextToTheHarnessChoice(t *testing.T) {
	r := newAttachRig(t)
	r.s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "OTHER", Text: "attach #4", Other: true})
	r.unchanged(t)
	if got := r.replies(adoptGroup); len(got) != 0 {
		t.Fatalf("replies %q to someone else's attach", got)
	}
	for _, text := range []string{"attachment please", "claude rex"} {
		if parsed, _ := parseAttach(text); parsed {
			t.Fatalf("%q read as attach", text)
		}
	}
}

// count is how many sent lines start with prefix.
func (r *attachRig) count(prefix string) int {
	n := 0
	for _, line := range r.wa.sent {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

// A good attach moves session 4 into the phone group and dresses it once: the name, the icon,
// the intro pin and one line in the old group. The old group then reaches no session.
func TestAttachMovesTheSessionAndDressesTheGroup(t *testing.T) {
	r := newAttachRig(t)
	r.send(adoptGroup, "attach #4")
	st := delivery.ReadSessions(r.dir, time.Now())
	if st.Group[adoptGroup] != 4 || st.Group[attachOld] != 0 {
		t.Fatalf("routing %v, want the new group on session 4 and the old one on none", st.Group)
	}
	if got := strings.TrimSpace(statedir.SessionFile(r.d, "moved-from")); got != attachOld {
		t.Fatalf("moved-from %q", got)
	}
	if _, err := chatgroups.LoadPendingGroup(r.dir, adoptGroup); !os.IsNotExist(err) {
		t.Fatalf("the phone group still waits: %v", err)
	}
	if len(r.wa.renamed) != 1 || r.wa.renamed[0] != adoptGroup+" #4 ouranos" {
		t.Fatalf("renamed %q", r.wa.renamed)
	}
	if r.count("pin "+adoptGroup) != 1 || r.count("pin "+attachOld) != 0 {
		t.Fatalf("pins in %q", r.wa.sent)
	}
	cleared := slices.Index(r.wa.sent, "clear "+adoptGroup)
	pinned := slices.IndexFunc(r.wa.sent, func(line string) bool { return strings.HasPrefix(line, "pin "+adoptGroup) })
	if cleared < 0 || cleared > pinned || r.count("clear "+attachOld) != 0 {
		t.Fatalf("sent %q, want only the new group cleared, before its pin", r.wa.sent)
	}
	if old := r.replies(attachOld); len(old) != 1 || !strings.Contains(old[0], "#4 ouranos") {
		t.Fatalf("old group heard %q", old)
	}
	if statedir.FileExists(filepath.Join(r.d, "group-name")) {
		t.Fatal("group-name was written")
	}
	rec, err := chatgroups.LoadMovedGroup(r.dir, attachOld)
	if err != nil || !rec.Dressed || rec.To != adoptGroup || rec.Session != 4 {
		t.Fatalf("moved record %+v %v", rec, err)
	}
}

// A dress step that fails keeps the move and says so; a second attach in the new group finishes
// only what is missing.
func TestAttachFinishesTheDressOnASecondAttach(t *testing.T) {
	r := newAttachRig(t)
	r.wa.renameErr = true
	r.send(adoptGroup, "attach #4")
	if st := delivery.ReadSessions(r.dir, time.Now()); st.Group[adoptGroup] != 4 {
		t.Fatal("a failed rename undid the move")
	}
	if rec, _ := chatgroups.LoadMovedGroup(r.dir, attachOld); rec.Dressed || rec.Renamed {
		t.Fatalf("record %+v after a failed rename", rec)
	}
	r.wa.renameErr = false
	r.send(adoptGroup, "attach #4")
	if len(r.wa.renamed) != 1 || r.count("pin "+adoptGroup) != 1 || len(r.replies(attachOld)) != 1 {
		t.Fatalf("renamed %q, sent %q: want each step once", r.wa.renamed, r.wa.sent)
	}
	if rec, _ := chatgroups.LoadMovedGroup(r.dir, attachOld); !rec.Dressed {
		t.Fatalf("record %+v, want dressed", rec)
	}
	// Once dressed, attach is plain text for the agent.
	r.send(adoptGroup, "attach #4 again")
	if q := readQueue(t, r.dir, 4); len(q) != 1 || !strings.Contains(q[0].Text, "attach #4 again") {
		t.Fatalf("queue %+v, want the attach text as an order", q)
	}
}

// A crash after the move files but before the pending record went: a second attach finishes it
// once, with no second rename, pin or old-group line.
func TestAttachAfterACrashFinishesOnce(t *testing.T) {
	r := newAttachRig(t)
	statedir.WriteFile(filepath.Join(r.d, "group"), adoptGroup+"\n")
	statedir.WriteFile(filepath.Join(r.d, "moved-from"), attachOld+"\n")
	if err := saveMovedGroup(r.dir, attachOld, chatgroups.MovedGroup{To: adoptGroup, Session: 4}); err != nil {
		t.Fatal(err)
	}
	r.send(adoptGroup, "attach #4")
	r.send(adoptGroup, "attach #4")
	if len(r.wa.renamed) != 1 || r.count("pin "+adoptGroup) != 1 || len(r.replies(attachOld)) != 1 {
		t.Fatalf("renamed %q, sent %q: want each step once", r.wa.renamed, r.wa.sent)
	}
	if _, err := chatgroups.LoadPendingGroup(r.dir, adoptGroup); !os.IsNotExist(err) {
		t.Fatalf("the phone group still waits: %v", err)
	}
}
