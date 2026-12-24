package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/wire"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/parking"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// fakeWA stands in for WhatsApp. It records what would have gone out.
type fakeWA struct {
	user, lid   string
	sent        []string
	unlinked    bool
	pairAsked   []string
	nextGroup   int
	left        []string
	unlinkedGr  []string
	unlinkErr   bool
	forgot      int
	groupErr    bool
	deleted     []string
	leaveErr    bool
	leaveErrFor map[string]bool // fails only these groups, so a test can fail one step
	deleteErr   bool
	steps       []string
	renamed     []string
	madeNames   []string // group names MakeGroup was asked for
	marks       chan string
	unreadFails int
	// onMark runs inside MarkUnread before it returns, so a test can act while a mark runs.
	onMark      func(msgID string)
	offline     bool // the socket is down while the device is still known
	renameErr   bool // Rename refuses, as WhatsApp does for a name it will not take
	pinErr      bool // PinMessage refuses, as WhatsApp does for a pin it will not take
	renameCalls int  // every Rename call, refused ones included
	deletes     chan string
	deleteFails int
	recovered   []string                         // collections Recover was asked for
	recoverFail map[string]bool                  // collections whose recovery gets no answer
	budgets     []map[appstate.WAPatchName]error // the recovery budget each DeleteChat call got
	mu          sync.Mutex                       // guards unreadFails, onMark, deleteFails and what Leave and DeleteChat record, which a late delete touches outside the server's lock
	hang        bool                             // a send waits until its context ends, like WhatsApp that never acks
	photos      [][]byte                         // group icons SetGroupPhoto was given
	photoErr    bool                             // SetGroupPhoto refuses, as WhatsApp does for a picture it will not take
	photoIQ     int                              // SetGroupPhoto answers with a WhatsApp IQ error of this code, as for a deleted group
	// makeGroup replaces MakeGroup when a test needs another outcome, and counts its calls.
	makeGroup func() (string, error)
	// joined is what the account is in, for an explicit recovery check.
	joined map[string]string
	// joinedErr makes JoinedGroups fail, as a read cut short by the network does.
	joinedErr error
	// onJoined runs while JoinedGroups answers, as a start that lands during the read does.
	onJoined func()
	// subGroups and facts describe the account's communities for workspace provisioning,
	// and madeParents, madeCommunity and makeCount record what a create was asked for.
	subGroups map[string][]string
	// onSubGroups runs inside SubGroups with no lock held, so a test can hold a directory read.
	onSubGroups   func(community string)
	facts         map[string]wsops.GroupFacts
	subErr        error
	subErrFor     map[string]error // fails only these communities, as WhatsApp does for one that is gone
	factsErr      error
	madeParents   []string
	madeCommunity []bool
	makeCount     int
	wrongParent   bool                  // a created worker group is reported under another community
	secrets       [][]byte              // the message secret each SendTextSecret was handed
	onSend        func(id string)       // runs inside SendTextSecret, before the fake returns
	ids           []string              // the message ids SendTextID was handed
	images        [][]byte              // the picture bytes SendImage was handed
	docIDs        []string              // the message id each SendDoc was handed
	docMimes      []string              // the mime type each SendDoc was handed
	captions      []string              // the caption each SendDoc or SendImage was handed
	uploads       []whatsmeow.MediaType // the kind of each Upload call
	uploadErr     error                 // Upload fails with this, as WhatsApp may
	onUpload      func(data []byte)     // runs inside Upload with no lock held, so a test can act while a file uploads
	reactions     []string              // "chat target emoji" for each SendReaction
	reactionIDs   []string              // the message id each SendReaction went out under
	quotes        []wire.QuoteRef       // the quote each SendTextQuote was handed
	quoteErr      error                 // SendTextQuote fails with this, as WhatsApp may
	clearErr      error                 // ClearChat fails with this, as WhatsApp may
	onClear       func(jid string)      // runs inside ClearChat with no lock held, so a test can act while a clear runs
	onLeave       func(jid string)      // runs inside Leave with no lock held, so a test can act while a leave waits on WhatsApp
	sendErr       error                 // SendText fails with this after recording the send, as WhatsApp may
	sendErrFor    map[string]error      // fails only the sends to these chats, so a test can refuse one chat
	idCount       int                   // how many fresh ids NewID has made
	// calls is every group change in the order it reached the fake, so a park test can check
	// the order of its steps. f.mu guards it, since a late chat delete writes it too.
	calls      []string
	unpinErr   error // UnpinMessage fails with this, as WhatsApp may
	unphotoErr error // RemoveGroupPhoto fails with this, as WhatsApp may
	archiveErr error // Archive fails with this, as WhatsApp may
	// unarchiveErr is what Unarchive fails with, as WhatsApp may. f.mu guards it, so a test can
	// clear it between two passes.
	unarchiveErr error
}

func (f *fakeWA) Unarchive(_ context.Context, jid string) error {
	f.record("unarchive " + jid)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.unarchiveErr
}

// record adds one group change to calls.
func (f *fakeWA) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeWA) UnpinMessage(_ context.Context, to, msgID, _ string) error {
	f.record("unpin " + to + " " + msgID)
	return f.unpinErr
}

func (f *fakeWA) RemoveGroupPhoto(_ context.Context, jid string) error {
	f.record("nophoto " + jid)
	return f.unphotoErr
}

func (f *fakeWA) Archive(_ context.Context, jid string) error {
	f.record("archive " + jid)
	return f.archiveErr
}

// NewID hands out a fresh id each time, so ids stay unique like real ones.
func (f *fakeWA) NewID() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idCount++
	return "FAKEID" + strconv.Itoa(f.idCount)
}

// ClearChat records the clear in sent, so a test sees it in order with the texts and pins.
func (f *fakeWA) ClearChat(_ context.Context, jid string) error {
	if f.onClear != nil {
		f.onClear(jid)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, "clear "+jid)
	f.calls = append(f.calls, "clear "+jid)
	return f.clearErr
}

func (f *fakeWA) SendReaction(_ context.Context, chat, target, emoji, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactions = append(f.reactions, chat+" "+target+" "+emoji)
	f.reactionIDs = append(f.reactionIDs, id)
	return nil
}

func (f *fakeWA) SendTextQuote(ctx context.Context, to, text, id string, q wire.QuoteRef, secret []byte) (string, error) {
	f.quotes = append(f.quotes, q)
	if f.quoteErr != nil {
		return "", f.quoteErr
	}
	if secret != nil {
		f.secrets = append(f.secrets, secret)
	}
	f.ids = append(f.ids, id)
	if _, err := f.SendText(ctx, to, text); err != nil {
		return "", err
	}
	return id, nil
}

func (f *fakeWA) Self() (string, string) { return f.user, f.lid }

// Connected is false while offline is set: the device is known but the socket is down.
func (f *fakeWA) Connected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.offline
}
func (f *fakeWA) SendText(ctx context.Context, to, text string) (string, error) {
	// Locked, so a test can wait on a send a background goroutine makes.
	f.mu.Lock()
	f.sent = append(f.sent, "text "+to+" "+text)
	err := f.sendErr
	if chatErr := f.sendErrFor[to]; chatErr != nil {
		err = chatErr
	}
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	if f.hang {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return "MSGID", nil
}
func (f *fakeWA) SendTextID(ctx context.Context, to, text, id string) (string, error) {
	f.ids = append(f.ids, id)
	if _, err := f.SendText(ctx, to, text); err != nil {
		return "", err
	}
	return id, nil
}
func (f *fakeWA) SendTextSecret(ctx context.Context, to, text, id string, secret []byte) (string, error) {
	f.secrets = append(f.secrets, secret)
	if f.onSend != nil {
		f.onSend(id)
	}
	// A cancelled deadline fails the send, as the real client would.
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if _, err := f.SendText(ctx, to, text); err != nil {
		return "", err
	}
	return id, nil
}

func (f *fakeWA) PinMessage(_ context.Context, to, msgID, id string) error {
	f.sent = append(f.sent, "pin "+to+" "+msgID)
	if f.pinErr {
		return errors.New("pin refused")
	}
	return nil
}
func (f *fakeWA) Upload(_ context.Context, data []byte, kind whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	if f.onUpload != nil {
		f.onUpload(data)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads = append(f.uploads, kind)
	return whatsmeow.UploadResponse{FileLength: uint64(len(data))}, f.uploadErr
}
func (f *fakeWA) SendDoc(ctx context.Context, to, name, mime, caption string, up whatsmeow.UploadResponse, id string) (string, error) {
	f.sent = append(f.sent, "doc "+to+" "+name)
	f.captions = append(f.captions, caption)
	f.docIDs = append(f.docIDs, id)
	f.docMimes = append(f.docMimes, mime)
	if f.hang {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return id, nil
}
func (f *fakeWA) SendImage(ctx context.Context, to string, pic wire.Picture, caption string, up whatsmeow.UploadResponse, id string) (string, error) {
	f.sent = append(f.sent, fmt.Sprintf("image %s %s %dx%d", to, pic.Mime, pic.Width, pic.Height))
	f.captions = append(f.captions, caption)
	f.images = append(f.images, pic.Data)
	if f.hang {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return id, nil
}
func (f *fakeWA) JoinedGroups(context.Context) (map[string]string, error) {
	if f.onJoined != nil {
		f.onJoined()
	}
	if f.joinedErr != nil {
		return nil, f.joinedErr
	}
	return f.joined, nil
}

func (f *fakeWA) InviteLink(_ context.Context, jid string) (string, error) {
	return "https://chat.whatsapp.com/FAKE" + jid[len(jid)-6:len(jid)-5], nil
}
func (f *fakeWA) MakeGroup(_ context.Context, name, parent string, community bool) (string, error) {
	f.madeNames = append(f.madeNames, name)
	var id string
	if f.makeGroup != nil {
		var err error
		if id, err = f.makeGroup(); err != nil {
			return "", err
		}
	} else {
		f.nextGroup++
		id = "12036300000000000" + string(rune('0'+f.nextGroup)) + "@g.us"
	}
	f.makeCount++
	f.madeParents = append(f.madeParents, parent)
	f.madeCommunity = append(f.madeCommunity, community)
	// A group this account made is one it is in, so JoinedGroups tells the truth. A made group
	// also reports the parent it was asked for, unless a test says otherwise.
	if f.joined == nil {
		f.joined = map[string]string{}
	}
	f.joined[id] = name
	if f.facts == nil {
		f.facts = map[string]wsops.GroupFacts{}
	}
	savedParent := parent
	if f.wrongParent && !community {
		savedParent = "120363999999999999@g.us"
	}
	f.facts[id] = wsops.GroupFacts{Name: name, Parent: savedParent}
	return id, nil
}

// SubGroups is what the account sees inside one community.
func (f *fakeWA) SubGroups(_ context.Context, community string) ([]string, error) {
	if f.onSubGroups != nil {
		f.onSubGroups(community)
	}
	if err, ok := f.subErrFor[community]; ok {
		return nil, err
	}
	if f.subErr != nil {
		return nil, f.subErr
	}
	return f.subGroups[community], nil
}

// GroupFacts is what the account sees about one group.
func (f *fakeWA) GroupFacts(_ context.Context, jid string) (wsops.GroupFacts, error) {
	if f.factsErr != nil {
		return wsops.GroupFacts{}, f.factsErr
	}
	facts, ok := f.facts[jid]
	if !ok {
		return wsops.GroupFacts{}, errors.New("no such group")
	}
	return facts, nil
}
func (f *fakeWA) Leave(_ context.Context, jid string) error {
	if f.onLeave != nil {
		f.onLeave(jid)
	}
	if f.leaveErr || f.leaveErrFor[jid] {
		return errors.New("leave failed")
	}
	// A late chat delete from an earlier leave runs outside the server's lock and writes steps too.
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, "leave")
	f.calls = append(f.calls, "leave "+jid)
	f.left = append(f.left, jid)
	delete(f.joined, jid)
	return nil
}
func (f *fakeWA) DeleteChat(ctx context.Context, jid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	budget, _ := ctx.Value(recoveryKey{}).(map[appstate.WAPatchName]error)
	f.budgets = append(f.budgets, budget)
	if f.deleteErr {
		return errors.New("delete failed")
	}
	select {
	case f.deletes <- jid:
	default:
	}
	if f.deleteFails > 0 {
		f.deleteFails--
		return errors.New("delete refused")
	}
	f.steps = append(f.steps, "delete")
	f.calls = append(f.calls, "delete "+jid)
	f.deleted = append(f.deleted, jid)
	return nil
}

// ForgetSession clears the linked user, as whatsmeow's Store.Delete clears Store.ID.
func (f *fakeWA) ForgetSession() error { f.forgot++; f.user, f.lid = "", ""; return nil }
func (f *fakeWA) Recover(_ context.Context, name appstate.WAPatchName) error {
	f.recovered = append(f.recovered, string(name))
	if f.recoverFail[string(name)] {
		return errors.New("no answer")
	}
	return nil
}
func (f *fakeWA) UnlinkGroup(_ context.Context, parent, jid string) error {
	if f.groupErr {
		return errors.New("community unlink failed")
	}
	f.unlinkedGr = append(f.unlinkedGr, jid)
	f.record("unlink " + jid)
	// An unlinked group no longer hangs under the community, so its facts say so too.
	if facts, ok := f.facts[jid]; ok {
		facts.Parent = ""
		f.facts[jid] = facts
	}
	return nil
}
func (f *fakeWA) Unlink() error {
	if f.unlinkErr {
		return errors.New("unlink failed")
	}
	f.unlinked = true
	return nil
}
func (f *fakeWA) PairCode(phone string) (string, error) {
	f.pairAsked = append(f.pairAsked, phone)
	return "ABCD-EFGH", nil
}

func newTestServer(t *testing.T) (*server, *fakeWA, string) {
	t.Helper()
	clearHarnessEnv(t)
	// A unix socket path has a short length limit, so the state folder is a short temp folder.
	dir, err := os.MkdirTemp("/tmp", "wm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	wa := &fakeWA{user: "62800000001@s.whatsapp.net", lid: "100000000000001@lid", marks: make(chan string, 16), deletes: make(chan string, 16)}
	notes := filepath.Join(dir, "notes")
	s := newServer(dir, "62800000001", wa, delivery.NewLimiter(60, 10, 60))
	testServers.Store(dir, s)
	// A real worker deadline costs 30 seconds. Here it is waited out at once, with the clock
	// moving by the wait, so no test spends that time and none depends on the wall clock.
	useFastWorkerWait(t)
	// The second chat delete stays out of the way of tests that count deletes; the tests for it set it short.
	s.deleteAgain = time.Hour
	// No test waits two minutes for the no-reader check; the tests for it fire it by hand.
	s.unwatchedTimer = func(time.Duration, func()) {}
	// Every start would add a line to its group. The tests for that line turn it on, and none of
	// them waits a real second for an effort.
	s.sayStarted = func(int, string) {}
	s.effortPauses = func() func() bool { return func() bool { return false } }
	s.notify = func(text string) { os.WriteFile(notes, []byte(text), 0600) }
	s.exit = func(int) { t.Fatal("daemon stopped") }
	// A session rename can still wait for an idle pane when a test ends. It must end before the
	// next test swaps the terminal runner it reads.
	t.Cleanup(s.wakes.Wait)
	return s, wa, dir
}

func TestSendGoesThroughFilterAndLimit(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := makeGroup(t, s, "@1")
	if r := s.handle(wire.Request{Cmd: "send", To: g, Text: "hi"}); !r.OK {
		t.Fatalf("send to own group: %+v", r)
	}
	// Only a group walkie made: never the self chat, a device of the account, or a stranger.
	for _, to := range []string{"self", "62800000001@s.whatsapp.net", "62800000001:5@s.whatsapp.net", "100000000000001@lid", "628111111111@s.whatsapp.net"} {
		if r := s.handle(wire.Request{Cmd: "send", To: to, Text: "hi"}); r.OK || r.Error != "NOT SENT: target not allowed" {
			t.Fatalf("send to %q: %+v", to, r)
		}
		doc := filepath.Join(dir, "d.md")
		os.WriteFile(doc, []byte("x"), 0o600)
		if r := s.handle(wire.Request{Cmd: "senddoc", To: to, File: doc}); r.OK || r.Error != "NOT SENT: target not allowed" {
			t.Fatalf("senddoc to %q: %+v", to, r)
		}
	}
	if len(wa.sent) != 1 || wa.sent[0] != "text "+g+" hi" {
		t.Fatalf("sent = %v", wa.sent)
	}
	for i := 0; i < 9; i++ {
		s.handle(wire.Request{Cmd: "send", To: g, Text: "x"})
	}
	// The minute cap is full, so the 11th send waits in the outbox instead of going out.
	before := len(wa.sent)
	if r := s.handle(wire.Request{Cmd: "send", To: g, Text: "x"}); !r.OK || r.Status != "queued" || len(wa.sent) != before {
		t.Fatalf("11th send: %+v, sent %d then %d", r, before, len(wa.sent))
	}
}

// The daemon leaves an Announcement only when its workspace record says it is being removed.
// Every other path keeps the refusal, so a close, a prune or a stray request cannot drop it.
func TestLeaveAnnouncementNeedsRemovingMark(t *testing.T) {
	const never = "the Announcement of a workspace is never left"
	rig := func(t *testing.T) (*server, *fakeWA, string, string, string) {
		s, wa, dir := newTestServer(t)
		c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "Claude"})
		if !c.OK {
			t.Fatalf("community %+v", c)
		}
		return s, wa, dir, c.ID, makeGroup(t, s, "@1 · ann")
	}
	record := func(t *testing.T, dir string, ws workspaces.Workspace) {
		t.Helper()
		if err := workspaces.SaveIn(dir, ws); err != nil {
			t.Fatal(err)
		}
	}
	base := workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: t.TempDir(), Name: "proj", Kind: "dir", Stage: wsops.StageAnnouncement}

	t.Run("mark set leaves the Announcement", func(t *testing.T) {
		s, wa, dir, _, g := rig(t)
		ws := base
		ws.Announcement, ws.Removing = g, true
		record(t, dir, ws)
		if r := s.handle(wire.Request{Cmd: "leave", To: g}); !r.OK || len(wa.left) != 1 || wa.left[0] != g {
			t.Fatalf("leave: %+v left=%v", r, wa.left)
		}
	})
	// Provisioning keeps the Announcement only in the workspace record, never in state/groups.
	const provisioned = "120363000000000777@g.us"
	t.Run("a provisioned Announcement is left with the mark", func(t *testing.T) {
		s, wa, dir, community, _ := rig(t)
		ws := base
		ws.Community, ws.Announcement, ws.Removing = community, provisioned, true
		record(t, dir, ws)
		wa.facts[provisioned] = wsops.GroupFacts{Name: "Announcement", Parent: community, Default: true}
		if r := s.handle(wire.Request{Cmd: "leave", To: provisioned}); !r.OK || len(wa.left) != 1 || wa.left[0] != provisioned {
			t.Fatalf("leave: %+v left=%v", r, wa.left)
		}
		// The community goes away once the account leaves its Announcement, so nothing is unlinked.
		if len(wa.unlinkedGr) != 0 {
			t.Fatalf("the Announcement was unlinked: %v", wa.unlinkedGr)
		}
	})
	t.Run("a group that is not the default group of the record's community is never left", func(t *testing.T) {
		s, wa, dir, community, _ := rig(t)
		ws := base
		ws.Community, ws.Announcement, ws.Removing = community, provisioned, true
		record(t, dir, ws)
		wa.facts[provisioned] = wsops.GroupFacts{Name: "Announcement", Parent: "120363000000000888@g.us", Default: true}
		if r := s.handle(wire.Request{Cmd: "leave", To: provisioned}); r.OK || len(wa.left) != 0 {
			t.Fatalf("a group of another community was left: %+v left=%v", r, wa.left)
		}
	})
	t.Run("a provisioned Announcement without the mark keeps the refusal", func(t *testing.T) {
		s, wa, dir, community, _ := rig(t)
		ws := base
		ws.Community, ws.Announcement = community, provisioned
		record(t, dir, ws)
		if r := s.handle(wire.Request{Cmd: "leave", To: provisioned}); r.OK || len(wa.left) != 0 {
			t.Fatalf("left without the mark: %+v left=%v", r, wa.left)
		}
	})
	t.Run("a provisioned Announcement is left on the retry after a failed leave", func(t *testing.T) {
		s, wa, dir, community, _ := rig(t)
		ws := base
		ws.Community, ws.Announcement, ws.Removing = community, provisioned, true
		record(t, dir, ws)
		wa.facts[provisioned] = wsops.GroupFacts{Name: "Announcement", Parent: community, Default: true}
		wa.leaveErrFor = map[string]bool{provisioned: true}
		if r := s.handle(wire.Request{Cmd: "leave", To: provisioned}); r.OK {
			t.Fatalf("a failed leave answered OK: %+v", r)
		}
		wa.leaveErrFor = nil
		wa.joined = map[string]string{provisioned: "Announcement"}
		if r := s.handle(wire.Request{Cmd: "leave", To: provisioned}); !r.OK || len(wa.left) != 1 || wa.left[0] != provisioned {
			t.Fatalf("retry: %+v left=%v", r, wa.left)
		}
	})
	t.Run("mark unset keeps the refusal", func(t *testing.T) {
		s, wa, dir, _, g := rig(t)
		ws := base
		ws.Announcement = g
		record(t, dir, ws)
		if r := s.handle(wire.Request{Cmd: "leave", To: g}); r.OK || !strings.Contains(r.Error, never) || len(wa.left) != 0 {
			t.Fatalf("left without the mark: %+v left=%v", r, wa.left)
		}
	})
	t.Run("an unreadable record keeps the refusal", func(t *testing.T) {
		s, wa, dir, _, g := rig(t)
		if err := os.MkdirAll(filepath.Join(dir, workspaces.DirName), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, workspaces.DirName, base.ID+".json"), []byte("{not json"), 0600); err != nil {
			t.Fatal(err)
		}
		if r := s.handle(wire.Request{Cmd: "leave", To: g}); r.OK || len(wa.left) != 0 {
			t.Fatalf("left with an unreadable record: %+v left=%v", r, wa.left)
		}
	})
	t.Run("the community id is never left", func(t *testing.T) {
		s, wa, dir, community, _ := rig(t)
		ws := base
		ws.Announcement, ws.Removing = community, true
		record(t, dir, ws)
		if r := s.handle(wire.Request{Cmd: "leave", To: community}); r.OK || len(wa.left) != 0 {
			t.Fatalf("the community was left: %+v left=%v", r, wa.left)
		}
	})
	t.Run("a group walkie never made is never left", func(t *testing.T) {
		s, wa, dir, _, _ := rig(t)
		const stranger = "120363999999999999@g.us"
		ws := base
		ws.Announcement, ws.Removing = stranger, true
		record(t, dir, ws)
		if r := s.handle(wire.Request{Cmd: "leave", To: stranger}); r.OK || len(wa.left) != 0 {
			t.Fatalf("a stranger group was left: %+v left=%v", r, wa.left)
		}
	})
}

func TestPairingAnotherAccountUnlinks(t *testing.T) {
	s, wa, _ := newTestServer(t)
	exited := 0
	s.exit = func(int) { exited++ }
	// The user hears about it before the daemon stops.
	exitsAtPush := -1
	s.notify = func(string) { exitsAtPush = exited }
	s.onPaired("628111111111")
	if !wa.unlinked || exited != 1 {
		t.Fatalf("unlinked=%v exits=%d", wa.unlinked, exited)
	}
	if r := s.handle(wire.Request{Cmd: "send", To: firstGroup, Text: "x"}); r.OK {
		t.Fatal("send allowed while linked to another account")
	}
	if exitsAtPush != 0 {
		t.Fatalf("exits when the push went out: %d, want 0", exitsAtPush)
	}

	// A setup number typed with plus, spaces and dashes is still the same account.
	s2, wa2, _ := newTestServer(t)
	s2 = newServer(s2.dir, "+62 800-000-001", wa2, delivery.NewLimiter(60, 10, 60))
	s2.exit = func(int) { t.Fatal("own account unlinked") }
	wa2.user = "62800000001@s.whatsapp.net"
	s2.onPaired("62800000001")
	if wa2.unlinked {
		t.Fatal("own account unlinked")
	}
}

func TestSocketIsPrivateAndAnswers(t *testing.T) {
	s, _, dir := newTestServer(t)
	sock := filepath.Join(dir, "meow.sock")
	ln, err := platform.ListenSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go s.serve(ln)
	if st, _ := os.Stat(sock); st.Mode().Perm() != 0600 {
		t.Fatalf("socket mode %v", st.Mode().Perm())
	}
	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	json.NewEncoder(conn).Encode(wire.Request{Cmd: "status"})
	line, _ := bufio.NewReader(conn).ReadString('\n')
	var r daemonapi.Response
	if json.Unmarshal([]byte(line), &r); !r.OK || r.Status != "linked" {
		t.Fatalf("status answer %q", line)
	}
	// The fields only the daemon fills never go out, so a request keeps its bytes.
	full := wire.Request{Cmd: "send", To: "1", CallerPID: 42, Media: &wire.UploadedFile{}, Read: &wire.FileRead{},
		SlotAt: time.Unix(1, 0), ParkFallback: true, ParkedLeave: "c"}
	if b, err := json.Marshal(full); err != nil || string(b) != `{"cmd":"send","to":"1"}` {
		t.Fatalf("a request with daemon-only fields = %s (%v)", b, err)
	}
	// No request text can say who the caller is, or set any other daemon-only field, under
	// any spelling of its name.
	var named wire.Request
	text := `{"cmd":"send",` +
		`"callerPID":42,"CallerPID":42,"callerpid":42,` +
		`"media":{},"Media":{},"MEDIA":{},"read":{},"Read":{},"READ":{},` +
		`"slotAt":"2020-01-01T00:00:00Z","SlotAt":"2020-01-01T00:00:00Z","slotat":"2020-01-01T00:00:00Z",` +
		`"parkFallback":true,"ParkFallback":true,"parkfallback":true,` +
		`"parkedLeave":"c","ParkedLeave":"c","parkedleave":"c"}`
	if err := json.Unmarshal([]byte(text), &named); err != nil {
		t.Fatal(err)
	}
	if named.CallerPID != 0 || named.Media != nil || named.Read != nil || !named.SlotAt.IsZero() || named.ParkFallback || named.ParkedLeave != "" {
		t.Fatalf("a request text set a daemon-only field: %+v", named)
	}
}

func TestWrongAccountWritesAndRunsNothing(t *testing.T) {
	s, wa, dir := newTestServer(t)
	exited := 0
	s.exit = func(int) { exited++ }
	// A stranger linked, and the unlink failed: the session still belongs to them.
	wa.user = "628111111111@s.whatsapp.net"
	wa.lid = ""
	wa.unlinkErr = true
	s.onPaired("628111111111")
	if exited != 1 {
		t.Fatalf("daemon did not stop after a wrong-account link (exits %d)", exited)
	}
	// The other phone still holds the link, so the user must be told to remove it there.
	if note, _ := os.ReadFile(filepath.Join(dir, "notes")); !strings.Contains(string(note), "unlink failed") {
		t.Fatalf("notice %q", note)
	}
	s.onMessage(wire.InMsg{Chat: "628111111111@s.whatsapp.net", ID: "X", Text: "stranger self chat"})
	if data, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl")); len(data) > 0 {
		t.Fatalf("inbox got %q", data)
	}
	if r := s.handle(wire.Request{Cmd: "send", To: firstGroup, Text: "x"}); r.OK {
		t.Fatal("send ran while linked to another account")
	}
	// Even without onPaired, a session of another account never writes or sends.
	s2, wa2, dir2 := newTestServer(t)
	wa2.user = "628111111111@s.whatsapp.net"
	s2.onMessage(wire.InMsg{Chat: "628111111111@s.whatsapp.net", ID: "Y", Text: "x"})
	if data, _ := os.ReadFile(filepath.Join(dir2, "inbox.jsonl")); len(data) > 0 {
		t.Fatalf("inbox got %q", data)
	}
	if r := s2.handle(wire.Request{Cmd: "send", To: firstGroup, Text: "x"}); r.OK {
		t.Fatal("send ran for another account")
	}
}

// Opening a pipe waits for a writer forever, and the daemon would hold its lock all that time,
// so every later request would hang too.
func TestDocPipeIsRefusedAtOnce(t *testing.T) {
	s, wa, dir := newTestServer(t)
	ownGroup(t, s)
	pipe := filepath.Join(dir, "pipe.md")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, r := range []wire.Request{{Cmd: "senddoc", To: firstGroup, File: pipe}, {Cmd: "send", To: firstGroup, Text: "after"}} {
		got := make(chan daemonapi.Response, 1)
		go func() { got <- s.handle(r) }()
		select {
		case a := <-got:
			if r.Cmd == "senddoc" && (a.OK || a.Error != "NOT SENT: cannot read "+pipe) {
				t.Fatalf("pipe: %+v", a)
			}
			if r.Cmd == "send" && !a.OK {
				t.Fatalf("send after the pipe: %+v", a)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s got no answer: the daemon hangs", r.Cmd)
		}
	}
	if len(wa.sent) != 1 || !strings.HasSuffix(wa.sent[0], "after") {
		t.Fatalf("sent %q, want only the text", wa.sent)
	}
}

func TestDroppedLinkForgetsSessionFirst(t *testing.T) {
	s, wa, dir := newTestServer(t)
	forgotAtExit, exited := -1, 0
	s.exit = func(int) { forgotAtExit, exited = wa.forgot, exited+1 }
	s.onLoggedOut()
	if forgotAtExit != 1 {
		t.Fatalf("session forgotten %d times before exit, want 1", forgotAtExit)
	}
	// The daemon stops once, and the inbox says the link is gone.
	if data, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl")); exited != 1 || !strings.Contains(string(data), "linkdropped") {
		t.Fatalf("exits %d, inbox %q", exited, data)
	}
}

// With less than sendBudget left, a send is refused before WhatsApp is called, so its
// NOT SENT is true and a retry cannot make a second copy.
func TestSendWithLittleTimeLeftIsRefusedBeforeWhatsApp(t *testing.T) {
	s, wa, dir := newTestServer(t)
	ownGroup(t, s)
	doc := filepath.Join(dir, "note.md")
	os.WriteFile(doc, []byte("x"), 0o600)
	for _, r := range []wire.Request{{Cmd: "send", To: firstGroup, Text: "late"}, {Cmd: "senddoc", To: firstGroup, File: doc}} {
		ctx, cancel := context.WithTimeout(context.Background(), sendBudget-time.Second)
		got := s.handleCtx(ctx, r)
		cancel()
		if got.OK || got.Error != "NOT SENT: too little time left, send again" {
			t.Fatalf("%s with little time left: %+v", r.Cmd, got)
		}
	}
	past, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	if r := s.handleCtx(past, wire.Request{Cmd: "send", To: firstGroup, Text: "late"}); r.OK || r.Error != "NOT SENT: timed out waiting for the walkie daemon" {
		t.Fatalf("send after the deadline: %+v", r)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("sent = %v", wa.sent)
	}
	// A refused send must not use up a rate limit slot, or the next real send could be refused.
	if n := len(s.limit.Sent); n != 0 {
		t.Fatalf("refused sends took %d rate limit slots", n)
	}
}

// A deadline that ends while WhatsApp has the message may mean it was delivered, so the
// answer must not say NOT SENT, or the caller sends it again.
func TestDeadlineInsideSendIsNotNotSent(t *testing.T) {
	s, wa, dir := newTestServer(t)
	ownGroup(t, s)
	old := sendBudget
	sendBudget = 0
	t.Cleanup(func() { sendBudget = old })
	wa.hang = true
	doc := filepath.Join(dir, "note.md")
	os.WriteFile(doc, []byte("x"), 0o600)
	pic := filepath.Join(dir, "shot.png")
	writePicture(t, pic, "png", 3, 2)
	for _, r := range []wire.Request{{Cmd: "send", To: firstGroup, Text: "slow"}, {Cmd: "senddoc", To: firstGroup, File: doc}, {Cmd: "sendimage", To: firstGroup, File: pic}} {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		got := s.handleCtx(ctx, r)
		cancel()
		if got.OK || got.Error != "no answer from WhatsApp in time; the message may have gone out" {
			t.Fatalf("%s cut off inside the call: %+v", r.Cmd, got)
		}
		// The message may land, so its id must come back for the sent list.
		if r.Cmd == "send" && (len(wa.ids) != 1 || wa.ids[0] == "" || got.ID != wa.ids[0]) {
			t.Fatalf("id %q, handed %v", got.ID, wa.ids)
		}
		if r.Cmd == "sendimage" && got.ID == "" {
			t.Fatalf("a cut off picture has no id: %+v", got)
		}
	}
	if len(wa.sent) != 3 {
		t.Fatalf("sent = %v, want every call to reach WhatsApp", wa.sent)
	}
}

func TestGroupSendRegistersItsIDBeforeWhatsApp(t *testing.T) {
	s, w, g := repoPinServer(t)
	w.onSend = func(context.Context) error {
		b, err := os.ReadFile(w.idsFile)
		if err != nil {
			return err
		}
		ids := strings.Fields(string(b))
		if len(ids) != 1 {
			return fmt.Errorf("want the id saved before the send, got %q", ids)
		}
		// The echo comes back about a second later; it must not become an order.
		if got := delivery.Route(delivery.ReadSessions(s.dir, time.Now()), wire.InMsg{Kind: "message", Chat: g, ID: ids[0], Text: "hi"}); len(got) != 0 {
			return fmt.Errorf("own message routed as an order: %+v", got)
		}
		return nil
	}
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "hi"})
	b, _ := os.ReadFile(w.idsFile)
	if !r.OK || strings.TrimSpace(string(b)) != r.ID {
		t.Fatalf("answer %+v, sent-ids %q", r, b)
	}
	// An id that cannot be saved sends nothing, so its echo can never come back as an order.
	s2, w2, g2 := repoPinServer(t)
	os.Mkdir(w2.idsFile, 0700)
	r2 := s2.handle(wire.Request{Cmd: "send", To: g2, Text: "hi"})
	if r2.OK || !strings.HasPrefix(r2.Error, "NOT SENT: cannot register message: ") || len(w2.sent) != 0 {
		t.Fatalf("answer %+v, sent %v", r2, w2.sent)
	}
}

func TestGroupsWriteFailureIsAnError(t *testing.T) {
	s, _, dir := newTestServer(t)
	os.Mkdir(filepath.Join(dir, "groups.tmp"), 0700) // the temp file cannot be written
	// The group is made, so its identity is reported, but saving it failed.
	r := s.handle(wire.Request{Cmd: "mkgroup", Name: "@1"})
	if r.OK || r.ID == "" || !strings.Contains(r.Error, "made but not saved") {
		t.Fatalf("mkgroup: %+v", r)
	}
	// A groups file that cannot be read refuses the request before any create is sent.
	s2, _, dir2 := newTestServer(t)
	os.Mkdir(filepath.Join(dir2, "groups"), 0700)
	if r := s2.handle(wire.Request{Cmd: "mkgroup", Name: "@1"}); r.OK || !strings.Contains(r.Error, "cannot read state/groups") {
		t.Fatalf("mkgroup with an unreadable groups file: %+v", r)
	}
}

func TestLeaveDeletesTheGroupChat(t *testing.T) {
	s, wa, _ := newTestServer(t)
	c1 := s.handle(wire.Request{Cmd: "mkcommunity", Name: "Agents"}).ID
	// Asking again must not spend the creation budget on a second community.
	if again := s.handle(wire.Request{Cmd: "mkcommunity", Name: "Agents"}); again.ID != c1 {
		t.Fatalf("second community made: %+v", again)
	}
	g := makeGroup(t, s, "@1")
	if r := s.handle(wire.Request{Cmd: "leave", To: g}); !r.OK {
		t.Fatalf("leave: %+v", r)
	}
	if len(wa.deleted) != 1 || wa.deleted[0] != g || strings.Join(wa.steps, ",") != "leave,delete" {
		t.Fatalf("deleted %v steps %v", wa.deleted, wa.steps)
	}
	if len(wa.unlinkedGr) != 1 {
		t.Fatal("not unlinked from the community first")
	}

	if r := s.handle(wire.Request{Cmd: "send", To: g, Text: "after leave"}); r.OK {
		t.Fatal("send to a left group allowed")
	}

	// A failed delete is not success: the chat is still there.
	s2, wa2, _ := newTestServer(t)
	g2 := s2.handle(wire.Request{Cmd: "mkgroup", Name: "@2"}).ID
	wa2.deleteErr = true
	if r := s2.handle(wire.Request{Cmd: "leave", To: g2}); r.OK || !strings.Contains(r.Error, "chat is still on the phone") {
		t.Fatalf("leave with failed delete: %+v", r)
	}
	if set, _, _ := clienv.GroupsIn(s2.dir); len(wa2.left) != 1 || set[g2] {
		t.Fatalf("failed delete: left=%v still listed=%v", wa2.left, set[g2])
	}

	// A failed leave deletes nothing.
	s3, wa3, _ := newTestServer(t)
	g3 := s3.handle(wire.Request{Cmd: "mkgroup", Name: "@3"}).ID
	wa3.leaveErr = true
	s3.handle(wire.Request{Cmd: "leave", To: g3})
	if len(wa3.deleted) != 0 {
		t.Fatalf("failed leave deleted %v", wa3.deleted)
	}

	// With a working leave, no id but a group walkie made is ever deleted.
	s4, wa4, _ := newTestServer(t)
	c := s4.handle(wire.Request{Cmd: "mkcommunity", Name: "Agents"}).ID
	for _, id := range []string{"120363999999999999@g.us", "self", c, "x"} {
		s4.handle(wire.Request{Cmd: "leave", To: id})
	}
	if len(wa4.deleted) != 0 || len(wa4.left) != 0 {
		t.Fatalf("deleted %v left %v", wa4.deleted, wa4.left)
	}
}

func TestGroupsNeedApprovalAndHaveALink(t *testing.T) {
	s, wa, _ := newTestServer(t)
	g := makeGroup(t, s, "Claude Code - x")
	_ = wa
	if r := s.handle(wire.Request{Cmd: "invitelink", To: g}); !r.OK || !strings.HasPrefix(r.ID, "https://chat.whatsapp.com/") {
		t.Fatalf("invitelink: %+v", r)
	}
	if r := s.handle(wire.Request{Cmd: "invitelink", To: "120363999999999999@g.us"}); r.OK {
		t.Fatal("invitelink for a group walkie did not make")
	}
}

// A photo in an accepted chat is saved and tagged like a self chat photo; anything else is not.
func TestInboxSavesPhotosFromOwnChatsOnly(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := makeGroup(t, s, "@1")
	calls := 0
	jpeg := func(context.Context) ([]byte, error) { calls++; return []byte("jpegbytes"), nil }
	broken := func(context.Context) ([]byte, error) { calls++; return nil, errors.New("gone") }
	s.onMessage(wire.InMsg{Chat: g, ID: "P1", Text: "lihat ini", Image: jpeg})
	s.onMessage(wire.InMsg{Chat: g, ID: "P2", Text: "", Image: broken})
	s.onMessage(wire.InMsg{Chat: "628111111111@s.whatsapp.net", ID: "P3", Text: "stranger", Image: jpeg})
	s.onMessage(wire.InMsg{Chat: g, ID: "../../evil", Text: "", Image: jpeg})
	if calls != 3 {
		t.Fatalf("downloads = %d, want 3 (never for another chat)", calls)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl"))
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 || strings.Contains(string(data), "stranger") {
		t.Fatalf("inbox = %q", data)
	}
	var m wire.InMsg
	json.Unmarshal([]byte(lines[0]), &m)
	saved := filepath.Join(dir, "media", "P1.jpg")
	if m.Text != "[image "+saved+"] lihat ini" {
		t.Fatalf("photo text = %q", m.Text)
	}
	if b, err := os.ReadFile(saved); err != nil || string(b) != "jpegbytes" {
		t.Fatalf("saved photo = %q (%v)", b, err)
	}
	if fi, _ := os.Stat(saved); fi.Mode().Perm() != 0o600 {
		t.Fatalf("photo mode = %v", fi.Mode().Perm())
	}
	json.Unmarshal([]byte(lines[1]), &m)
	if m.Text != "[image (not downloaded)]" {
		t.Fatalf("failed photo text = %q", m.Text)
	}
	json.Unmarshal([]byte(lines[2]), &m)
	if !strings.HasPrefix(m.Text, "[image "+filepath.Join(dir, "media")+string(filepath.Separator)) {
		t.Fatalf("a strange id wrote outside media: %q", m.Text)
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "evil.jpg")); err == nil {
		t.Fatal("a strange id wrote outside the state folder")
	}
	// Text next to a voice note is dropped: the watcher needs the bare tag to transcribe it.
	s.onMessage(wire.InMsg{Chat: g, ID: "V1", Text: "hi", Voice: jpeg})
	data, _ = os.ReadFile(filepath.Join(dir, "inbox.jsonl"))
	lines = strings.Split(strings.TrimSpace(string(data)), "\n")
	json.Unmarshal([]byte(lines[len(lines)-1]), &m)
	if m.Text != "[voice "+filepath.Join(dir, "media", "V1.opus")+"]" {
		t.Fatalf("voice text = %q", m.Text)
	}
}

// A download that never answers must not stop the worker: it gives up at daemonapi.MediaTimeout and the
// message is still kept, so the messages behind it and the logout can go on.
func TestHungDownloadGivesUpAtMediaTimeout(t *testing.T) {
	s, _, dir := newTestServer(t)
	old := daemonapi.MediaTimeout
	daemonapi.MediaTimeout = 50 * time.Millisecond
	t.Cleanup(func() { daemonapi.MediaTimeout = old })
	g := makeGroup(t, s, "@1")
	hung := func(ctx context.Context) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() }
	done := make(chan struct{})
	start := time.Now()
	go func() {
		s.onMessage(wire.InMsg{Chat: g, ID: "H1", Image: hung})
		s.onMessage(wire.InMsg{Chat: g, ID: "H2", Voice: hung})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("onMessage still waits for a hung download")
	}
	// Two downloads, each held until daemonapi.MediaTimeout, so a fixed shorter deadline shows here.
	if took := time.Since(start); took < 2*daemonapi.MediaTimeout {
		t.Fatalf("gave up after %v, before daemonapi.MediaTimeout ran out twice", took)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl"))
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{"[image (not downloaded)]", "[voice (not downloaded)]"}
	if len(lines) != len(want) {
		t.Fatalf("inbox = %q", data)
	}
	for i, w := range want {
		var m wire.InMsg
		json.Unmarshal([]byte(lines[i]), &m)
		if m.Text != w {
			t.Fatalf("line %d text = %q, want %q", i, m.Text, w)
		}
	}
}

func (f *fakeWA) SetGroupPhoto(_ context.Context, jid string, icon []byte) (string, error) {
	f.record("photo " + jid)
	if f.photoErr {
		return "", errors.New("whatsapp refused the picture")
	}
	if f.photoIQ != 0 {
		return "", &whatsmeow.IQError{Code: f.photoIQ, Text: "not-authorized"}
	}
	f.photos = append(f.photos, icon)
	return "pic_1", nil
}

func (f *fakeWA) Rename(_ context.Context, jid, name string) error {
	f.renameCalls++
	f.record("rename " + jid + " " + name)
	if f.renameErr {
		return errors.New("rename failed")
	}
	f.renamed = append(f.renamed, jid+" "+name)
	return nil
}

// A channel lets tests observe marks without sharing a slice.
func (f *fakeWA) MarkUnread(_ context.Context, jid, msgID string) error {
	f.mu.Lock()
	onMark := f.onMark
	f.mu.Unlock()
	if onMark != nil {
		onMark(msgID)
	}
	f.marks <- jid + " " + msgID
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unreadFails > 0 {
		f.unreadFails--
		return errors.New("mark refused")
	}
	return nil
}

func (f *fakeWA) failNextMark() {
	f.mu.Lock()
	f.unreadFails = 1
	f.mu.Unlock()
}

// nextMark waits for the next unread mark the server sends, or fails the test.
func nextMark(t *testing.T, f *fakeWA) string {
	t.Helper()
	select {
	case m := <-f.marks:
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("no unread mark came")
		return ""
	}
}

type readStateWA struct {
	*fakeWA
	stateMu  sync.Mutex
	unread   bool
	calls    map[string]int
	readDone chan struct{}
	applied  chan string
}

func (w *readStateWA) MarkUnread(ctx context.Context, jid, msgID string) error {
	w.stateMu.Lock()
	w.calls[msgID]++
	repeat := w.calls[msgID] > 1
	w.stateMu.Unlock()
	if repeat {
		// A late write waits until the phone has read the first mark.
		select {
		case <-w.readDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	w.stateMu.Lock()
	w.unread = true
	w.stateMu.Unlock()
	w.applied <- msgID
	return nil
}

func TestMarkUnreadReadStateStaysRead(t *testing.T) {
	s, wa, _ := newTestServer(t)
	w := &readStateWA{fakeWA: wa, calls: make(map[string]int), readDone: make(chan struct{}), applied: make(chan string, 8)}
	s.wa = w
	g := makeGroup(t, s, "CC - read test")
	if r := s.handle(wire.Request{Cmd: "markunread", To: g, Text: "MSG1"}); !r.OK {
		t.Fatalf("first unread request: %+v", r)
	}
	if got := <-w.applied; got != "MSG1" {
		t.Fatalf("initial unread ID: %q", got)
	}
	w.stateMu.Lock()
	w.unread = false
	w.stateMu.Unlock()
	close(w.readDone)
	// The old bug marked the chat unread again about 2 s after the first mark. Wait longer than
	// that, so a late mark is seen. A shorter wait would pass while the bug was back.
	select {
	case got := <-w.applied:
		t.Fatalf("unread restored after the phone read the reply: %q", got)
	case <-time.After(3 * time.Second):
	}
	w.stateMu.Lock()
	read := !w.unread
	w.stateMu.Unlock()
	if !read {
		t.Fatal("chat did not stay read")
	}
	if r := s.handle(wire.Request{Cmd: "markunread", To: g, Text: "MSG2"}); !r.OK {
		t.Fatalf("new reply unread request: %+v", r)
	}
	if got := <-w.applied; got != "MSG2" {
		t.Fatalf("new reply ID: %q", got)
	}
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	if !w.unread || w.calls["MSG1"] != 1 || w.calls["MSG2"] != 1 {
		t.Fatalf("new reply must get exactly one mark: unread=%t calls=%v", w.unread, w.calls)
	}
}

func TestMarkPatchNamesTheMessage(t *testing.T) {
	p, err := markPatch("120363000000000001@g.us", "MSG1")
	if err != nil {
		t.Fatal(err)
	}
	r := p.Mutations[0].Value.GetMarkChatAsReadAction()
	if r.GetRead() || len(r.GetMessageRange().GetMessages()) != 1 {
		t.Fatalf("patch %+v", r)
	}
	k := r.GetMessageRange().GetMessages()[0].GetKey()
	if k.GetID() != "MSG1" || !k.GetFromMe() || k.GetRemoteJID() != "120363000000000001@g.us" {
		t.Fatalf("key %+v", k)
	}
	p, _ = markPatch("120363000000000001@g.us", "")
	if n := len(p.Mutations[0].Value.GetMarkChatAsReadAction().GetMessageRange().GetMessages()); n != 0 {
		t.Fatalf("no id still named %d messages", n)
	}
}

// liveSession makes state/sessions/<n> live, as walkie start and a watcher leave it.
func liveSession(t *testing.T, dir string, n int, group string) {
	t.Helper()
	d := filepath.Join(dir, "sessions", strconv.Itoa(n))
	os.MkdirAll(d, 0o700)
	os.WriteFile(filepath.Join(d, "seen"), []byte(strconv.FormatInt(time.Now().Unix(), 10)), 0o600)
	os.WriteFile(filepath.Join(d, "sent-ids"), []byte("SENT"+strconv.Itoa(n)+"\n"), 0o600)
	if group != "" {
		os.WriteFile(filepath.Join(d, "group"), []byte(group), 0o600)
	}
}

func readQueue(t *testing.T, dir string, n int) []delivery.Routed {
	t.Helper()
	p := filepath.Join(dir, "sessions", strconv.Itoa(n), "queue.jsonl")
	data, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Fatalf("queue mode %v", st.Mode().Perm())
	}
	var out []delivery.Routed
	if strings.TrimSpace(string(data)) == "" {
		return nil
	}
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r delivery.Routed
		if json.Unmarshal([]byte(l), &r) != nil {
			t.Fatalf("bad queue line %q", l)
		}
		out = append(out, r)
	}
	return out
}

func TestIncomingItemsAreQueuedPerSession(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := makeGroup(t, s, "CC - x")
	g2 := makeGroup(t, s, "CC - y")
	liveSession(t, dir, 1, g)
	liveSession(t, dir, 2, g2)
	self := "62800000001@s.whatsapp.net"

	s.onMessage(wire.InMsg{Chat: g, ID: "G1", Text: "gas"})
	s.onMessage(wire.InMsg{Chat: g2, ID: "G2", Text: "?"})
	s.onReaction(wire.InMsg{Chat: g2, ID: "R1", Text: "👍", Target: "SENT2"})
	// The self chat reaches no queue: no @k, swipe-reply or reaction there picks a session.
	s.onMessage(wire.InMsg{Chat: self, ID: "M1", Text: "@2 cek"})
	s.onMessage(wire.InMsg{Chat: self, ID: "M2", Text: "ok", Quoted: "SENT1"})
	s.onReaction(wire.InMsg{Chat: self, ID: "R2", Text: "👍", Target: "SENT1"})
	// A stranger's chat reaches no queue.
	s.onMessage(wire.InMsg{Chat: "628111111111@s.whatsapp.net", ID: "X1", Text: "@1 hi"})

	q1, q2 := readQueue(t, dir, 1), readQueue(t, dir, 2)
	if len(q1) != 1 || q1[0].ID != "G1" || q1[0].Kind != "ORDER" {
		t.Fatalf("queue 1 %+v", q1)
	}
	if len(q2) != 2 || q2[0].Kind != "STATUS" || q2[1].Kind != "REACTION" || q2[1].Target != "SENT2" {
		t.Fatalf("queue 2 %+v", q2)
	}
	// The inbox still gets every kept item, for watchers started before the upgrade.
	if data, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl")); strings.Count(string(data), "\n") != 3 {
		t.Fatalf("inbox %q", data)
	}
	if st, _ := os.Stat(filepath.Join(dir, "inbox.jsonl")); st.Mode().Perm() != 0600 {
		t.Fatalf("inbox mode %v", st.Mode().Perm())
	}

	// A removed reaction, one with no target and one seen while another account is linked
	// write nothing.
	before, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl"))
	s.onReaction(wire.InMsg{Chat: g2, ID: "R3", Text: "", Target: "SENT2"})
	s.onReaction(wire.InMsg{Chat: g2, ID: "R4", Text: "👍", Target: ""})
	wa.user = "628111111111@s.whatsapp.net"
	s.onReaction(wire.InMsg{Chat: g2, ID: "R5", Text: "👍", Target: "SENT2"})
	after, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl"))
	if len(after) != len(before) || len(readQueue(t, dir, 2)) != 2 {
		t.Fatalf("inbox %q, queue 2 %+v", after, readQueue(t, dir, 2))
	}
}

func TestQuotedIDComesFromTheReply(t *testing.T) {
	reply := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("ok"), ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("SENT1")}}}
	if q := quotedID(reply); q != "SENT1" {
		t.Fatalf("quoted %q", q)
	}
	photo := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("SENT2")}}}
	if q := quotedID(photo); q != "SENT2" {
		t.Fatalf("photo quoted %q", q)
	}
	if q := quotedID(&waE2E.Message{Conversation: proto.String("hi")}); q != "" {
		t.Fatalf("plain quoted %q", q)
	}
	ci := &waE2E.ContextInfo{StanzaID: proto.String("SENT3")}
	for _, m := range []*waE2E.Message{
		{AudioMessage: &waE2E.AudioMessage{ContextInfo: ci}},
		{VideoMessage: &waE2E.VideoMessage{ContextInfo: ci}},
		{DocumentMessage: &waE2E.DocumentMessage{ContextInfo: ci}},
	} {
		if q := quotedID(m); q != "SENT3" {
			t.Fatalf("quoted %q for %v", q, m)
		}
	}
}

// nextDelete waits for the next chat delete the server sends, or fails the test.
func nextDelete(t *testing.T, f *fakeWA) string {
	t.Helper()
	select {
	case d := <-f.deletes:
		return d
	case <-time.After(2 * time.Second):
		t.Fatal("no chat delete came")
		return ""
	}
}

// noDelete fails the test when a chat delete comes within a short wait.
func noDelete(t *testing.T, f *fakeWA) {
	t.Helper()
	select {
	case d := <-f.deletes:
		t.Fatalf("unexpected chat delete %q", d)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestLeaveDeletesTheChatAgainLater(t *testing.T) {
	s, wa, _ := newTestServer(t)
	s.deleteAgain = 50 * time.Millisecond
	s.handle(wire.Request{Cmd: "mkcommunity", Name: "Agents"})
	g := makeGroup(t, s, "@1")
	// The community-unlink message can land after the first delete and bring the chat back,
	// so a second delete follows on its own, after the answer.
	if r := s.handle(wire.Request{Cmd: "leave", To: g}); !r.OK || r.Status != "" {
		t.Fatalf("leave: %+v", r)
	}
	if d := nextDelete(t, wa); d != g {
		t.Fatalf("first delete %q", d)
	}
	if d := nextDelete(t, wa); d != g {
		t.Fatalf("second delete %q", d)
	}
	noDelete(t, wa)

	// A failed first delete still gets its second try, and a failed second one is only logged.
	// Both fail from the start, so the failure path always runs, whatever the timing.
	g2 := makeGroup(t, s, "@2")
	wa.mu.Lock()
	wa.deleteFails = 2
	wa.mu.Unlock()
	if r := s.handle(wire.Request{Cmd: "leave", To: g2}); r.OK || !strings.Contains(r.Error, "chat is still on the phone") {
		t.Fatalf("leave with failed delete: %+v", r)
	}
	nextDelete(t, wa)
	nextDelete(t, wa)
	noDelete(t, wa)

	// A failed leave sends no delete, first or second.
	g3 := makeGroup(t, s, "@3")
	wa.leaveErr = true
	s.handle(wire.Request{Cmd: "leave", To: g3})
	noDelete(t, wa)
	wa.leaveErr = false

	// No JID walkie did not make is ever deleted.
	for _, id := range []string{"120363999999999999@g.us", "self", "62800000001@s.whatsapp.net", "", "x"} {
		s.handle(wire.Request{Cmd: "leave", To: id})
	}
	noDelete(t, wa)
}

func TestSecondDeleteSkipsWhileLinkedToAnotherAccount(t *testing.T) {
	s, wa, _ := newTestServer(t)
	s.deleteAgain = 100 * time.Millisecond
	g := makeGroup(t, s, "@1")
	s.handle(wire.Request{Cmd: "leave", To: g})
	nextDelete(t, wa)
	// The link moved to another account before the second delete went out.
	s.mu.Lock()
	s.wrong = true
	s.mu.Unlock()
	noDelete(t, wa)
}

// leftGroups reads state/left-groups as a sorted, comma-joined list.
func leftGroups(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "left-groups"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	ids := strings.Fields(string(data))
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

func TestDeleteLeftOnlyTouchesLeftGroups(t *testing.T) {
	s, wa, _ := newTestServer(t)
	s.handle(wire.Request{Cmd: "mkcommunity", Name: "Agents"})
	gone := makeGroup(t, s, "@1")
	func() string { makeGroup(t, s, "@2"); return "" }() // a live group, never deleted by deleteleft
	s.handle(wire.Request{Cmd: "leave", To: gone})
	nextDelete(t, wa) // the delete leave itself sends
	r := s.handle(wire.Request{Cmd: "deleteleft"})
	if !r.OK || r.Status != "deleted 1" {
		t.Fatalf("deleteleft: %+v", r)
	}
	if d := nextDelete(t, wa); d != gone {
		t.Fatalf("deleted %q, want %q", d, gone)
	}
	noDelete(t, wa)

	// A failed delete is listed, and the others still go out.
	other := makeGroup(t, s, "@3")
	s.handle(wire.Request{Cmd: "leave", To: other})
	nextDelete(t, wa)
	wa.mu.Lock()
	wa.deleteFails = 1
	wa.mu.Unlock()
	r = s.handle(wire.Request{Cmd: "deleteleft"})
	if r.OK || !strings.Contains(r.Error, "deleted 1 of 2") || !strings.Contains(r.Error, "failed:") {
		t.Fatalf("deleteleft with one failure: %+v", r)
	}
	nextDelete(t, wa)
	nextDelete(t, wa)
	noDelete(t, wa)
	// One request may ask the phone for a recovery only once, so its deletes share a budget.
	wa.mu.Lock()
	budgets := wa.budgets
	wa.mu.Unlock()
	last := budgets[len(budgets)-2:]
	if last[0] == nil || reflect.ValueOf(last[0]).Pointer() != reflect.ValueOf(last[1]).Pointer() {
		t.Fatal("the deletes of one deleteleft did not share a recovery budget")
	}

	// Nothing is deleted while linked to another account.
	s.mu.Lock()
	s.wrong = true
	s.mu.Unlock()
	if r := s.handle(wire.Request{Cmd: "deleteleft"}); r.OK {
		t.Fatalf("deleteleft on another account: %+v", r)
	}
	noDelete(t, wa)
	// A left-groups file that names a live group, the community, a user or junk deletes none
	// of them: only a group left for good is fair game.
	s2, wa2, dir2 := newTestServer(t)
	c := s2.handle(wire.Request{Cmd: "mkcommunity", Name: "Agents"}).ID
	live := makeGroup(t, s2, "@1")
	junk := strings.Join([]string{live, c, "62800000001@s.whatsapp.net", "self", "", "x"}, "\n")
	if err := os.WriteFile(filepath.Join(dir2, "left-groups"), []byte(junk), 0600); err != nil {
		t.Fatal(err)
	}
	if r := s2.handle(wire.Request{Cmd: "deleteleft"}); !r.OK || r.Status != "deleted 0" {
		t.Fatalf("deleteleft: %+v", r)
	}
	noDelete(t, wa2)
}

// A new test, not a row above: the cases need a parked list and claims the test above has not.
// A parked or claimed group is not in state/groups, yet walkie still owns it, so a start must
// never mark it left. A list it cannot read cannot say which group is free, so no new id goes.
func TestBackfillSkipsParkedAndClaimedGroups(t *testing.T) {
	const (
		parked  = "120363000000000501@g.us"
		claimed = "120363000000000502@g.us"
		stray   = "120363000000000503@g.us"
		old     = "120363000000000504@g.us"
	)
	rig := func(t *testing.T) (*server, string) {
		t.Helper()
		s, _, dir := newTestServer(t)
		at := time.Date(2026, 11, 26, 4, 29, 0, 0, time.UTC)
		if err := addParked(dir, workspaces.ParkedGroup{ID: parked, Number: 1, Parked: at}); err != nil {
			t.Fatal(err)
		}
		if err := parking.SaveClaims(dir, []workspaces.ParkedClaim{{ParkedGroup: workspaces.ParkedGroup{ID: claimed, Number: 2, Parked: at}, Claimed: at}}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "left-groups"), []byte(old+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		inbox := strings.Join([]string{
			`{"kind":"msg","chat":"` + parked + `","id":"A","time":1}`,
			`{"kind":"msg","chat":"` + claimed + `","id":"B","time":2}`,
			`{"kind":"msg","chat":"` + stray + `","id":"C","time":3}`,
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(dir, "inbox.jsonl"), []byte(inbox), 0600); err != nil {
			t.Fatal(err)
		}
		return s, dir
	}

	t.Run("parked and claimed groups stay out, a group in no list goes in", func(t *testing.T) {
		s, dir := rig(t)
		s.backfillLeft()
		if got, want := leftGroups(t, dir), stray+","+old; got != want {
			t.Fatalf("left-groups %q, want %q", got, want)
		}
	})

	for _, file := range []string{parking.ParkedGroupsFile, workspaces.ParkedClaimsFile} {
		t.Run(file+" that cannot be read marks no new id", func(t *testing.T) {
			s, dir := rig(t)
			if err := os.WriteFile(filepath.Join(dir, file), []byte("not json"), 0600); err != nil {
				t.Fatal(err)
			}
			s.backfillLeft()
			data, err := os.ReadFile(filepath.Join(dir, "left-groups"))
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != old+"\n" {
				t.Fatalf("left-groups %q, want it as it was", data)
			}
		})
	}
	t.Run("a live group, the community and chats that are no group are not marked left", func(t *testing.T) {
		s, _, dir := newTestServer(t)
		c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "Agents"}).ID
		live := makeGroup(t, s, "@1")
		var inbox strings.Builder
		for _, chat := range []string{live, c, "62800000001@s.whatsapp.net", "100000000000001@lid"} {
			inbox.WriteString(`{"kind":"msg","chat":"` + chat + `","id":"A","time":1}` + "\n")
		}
		if err := os.WriteFile(filepath.Join(dir, "inbox.jsonl"), []byte(inbox.String()), 0600); err != nil {
			t.Fatal(err)
		}
		s.backfillLeft()
		if got := leftGroups(t, dir); got != "" {
			t.Fatalf("left-groups %q, want none", got)
		}
	})
}

func TestRecoverAsksForBothCollections(t *testing.T) {
	s, wa, _ := newTestServer(t)
	r := s.handle(wire.Request{Cmd: "recover"})
	if !r.OK || r.Status != "regular_high recovered; regular_low recovered" {
		t.Fatalf("recover: %+v", r)
	}
	if got := strings.Join(wa.recovered, ","); got != "regular_high,regular_low" {
		t.Fatalf("asked for %q", got)
	}
	// One collection with no answer: not ok, and the answer says which.
	wa.recoverFail = map[string]bool{"regular_low": true}
	r = s.handle(wire.Request{Cmd: "recover"})
	if r.OK || r.Error != "regular_high recovered; regular_low no answer" {
		t.Fatalf("recover with no answer: %+v", r)
	}
	// Linked to another account: refused, nothing asked.
	before := len(wa.recovered)
	s.mu.Lock()
	s.wrong = true
	s.mu.Unlock()
	if r := s.handle(wire.Request{Cmd: "recover"}); r.OK || len(wa.recovered) != before {
		t.Fatalf("recover on another account: %+v asked=%v", r, wa.recovered[before:])
	}
}

// whatsmeow runs the event handler for one event at a time, and the phone's recovery answer
// queues behind it. So while a request holds s.mu, no event may wait for the lock, and only a
// recovery event for the right collection ends a recovery wait.
func TestEventHandlerNeverWaitsForTheLock(t *testing.T) {
	s, _, dir := newTestServer(t)
	ownGroup(t, s)
	group, _ := types.ParseJID(firstGroup)
	s.activityProbe = startGroupActivityProbe(group, types.JID{}, types.JID{}, &probeBuffer{}, time.Now, time.Minute, func(string) {})
	defer s.activityProbe.Close()
	exited := make(chan int, 1)
	s.exit = func(code int) { exited <- code }
	rec := newRecoveries()
	handle := eventHandler(s, nil, newInbound(), rec, make(chan struct{}, 1), make(chan struct{}, 1))

	self, _ := types.ParseJID(firstGroup)
	msg := &events.Message{Info: types.MessageInfo{MessageSource: types.MessageSource{Chat: self, IsFromMe: true}, ID: "M1", Timestamp: time.Now()},
		Message: &waE2E.Message{Conversation: proto.String("hi")}}

	s.mu.Lock() // a request holds the lock through a recovery wait
	start := time.Now()
	handle(&events.ChatPresence{MessageSource: types.MessageSource{Chat: group}, State: types.ChatPresenceComposing})
	handle(msg)
	handle(&events.PairSuccess{ID: types.NewJID("62800000001", types.DefaultUserServer)})
	handle(&events.PairSuccess{ID: types.NewJID("62800000001", types.DefaultUserServer)}) // nobody reads paired
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("the event handler waited %v while the lock was held", d)
	}

	// Only a recovery event for the waited collection ends the wait.
	woke := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		woke <- rec.wait(ctx, appstate.WAPatchRegularHigh, func() error { return nil })
	}()
	time.Sleep(50 * time.Millisecond)
	handle(&events.AppStateSyncComplete{Name: appstate.WAPatchRegularHigh}) // a plain sync, no recovery
	handle(&events.AppStateSyncComplete{Name: appstate.WAPatchRegularLow, Recovery: true})
	select {
	case err := <-woke:
		t.Fatalf("the wait ended without its recovery: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	handle(&events.AppStateSyncComplete{Name: appstate.WAPatchRegularHigh, Recovery: true})
	if err := <-woke; err != nil {
		t.Fatalf("wait: %v", err)
	}

	// A logout queued behind the message lets the message reach the inbox before the exit.
	handle(&events.LoggedOut{})
	s.mu.Unlock()
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("the logout never ran")
	}
	data, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl"))
	if i, j := strings.Index(string(data), `"M1"`), strings.Index(string(data), "linkdropped"); i < 0 || j < i {
		t.Fatalf("the message must come before the logout in the inbox: %s", data)
	}
}

func TestForwardingMetadataFromEvents(t *testing.T) {
	for _, kind := range []string{"text", "image", "audio"} {
		t.Run(kind, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			ownGroup(t, s)
			ci := &waE2E.ContextInfo{IsForwarded: proto.Bool(true)}
			msg := &waE2E.Message{}
			switch kind {
			case "text":
				msg.ExtendedTextMessage = &waE2E.ExtendedTextMessage{Text: proto.String("hello"), ContextInfo: ci}
			case "image":
				msg.ImageMessage = &waE2E.ImageMessage{Caption: proto.String("photo"), ContextInfo: ci}
			case "audio":
				msg.AudioMessage = &waE2E.AudioMessage{ContextInfo: ci}
			}
			evt := &events.Message{Info: types.MessageInfo{MessageSource: types.MessageSource{Chat: types.NewJID("120363000000000001", types.GroupServer), IsFromMe: true}, ID: "FORWARDED", Timestamp: time.Now()}, RawMessage: &waE2E.Message{DeviceSentMessage: &waE2E.DeviceSentMessage{Message: &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: msg}}}}}
			evt.UnwrapRaw()
			eventHandler(s, nil, newInbound(), newRecoveries(), make(chan struct{}, 1), make(chan struct{}, 1))(evt)
			deadline := time.Now().Add(2 * time.Second)
			for {
				data, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl"))
				if len(data) > 0 {
					var got wire.InMsg
					if err := json.Unmarshal(bytes.TrimSpace(data), &got); err != nil {
						t.Fatal(err)
					}
					if !got.Forwarded {
						t.Fatalf("forwarding lost in %s", data)
					}
					if kind == "text" && got.Text != "hello" {
						t.Fatalf("text lost: %q", got.Text)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("event not delivered")
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}

// restartServer is a second daemon over a state folder an earlier one used, the way a
// restarted daemon finds it: nothing in memory, only the files on disk.
func restartServer(t *testing.T, dir string) (*server, *fakeWA) {
	t.Helper()
	wa := &fakeWA{user: "62800000001@s.whatsapp.net", lid: "100000000000001@lid", deletes: make(chan string, 16)}
	s := newServer(dir, "62800000001", wa, delivery.NewLimiter(60, 10, 60))
	s.deleteAgain = time.Hour
	s.exit = func(int) { t.Fatal("daemon stopped") }
	return s, wa
}

// TestLeaveCleanupRetry checks that a leave is only called done when the group was left and
// its chat deleted, and that every partial result can be finished by a later try.
func TestLeaveCleanupRetry(t *testing.T) {
	t.Run("failed chat deletion is reported and retried", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		g := makeGroup(t, s, "@1")
		wa.mu.Lock()
		wa.deleteFails = 1
		wa.mu.Unlock()
		r := s.handle(wire.Request{Cmd: "leave", To: g})
		if r.OK || !strings.Contains(r.Error, "still on the phone") {
			t.Fatalf("leave with failed delete: %+v", r)
		}
		if len(wa.left) != 1 || len(wa.deleted) != 0 {
			t.Fatalf("left %v deleted %v", wa.left, wa.deleted)
		}
		if set, _, _ := clienv.GroupsIn(s.dir); set[g] {
			t.Fatal("group still listed as live")
		}
		if got := leftGroups(t, dir); got != g {
			t.Fatalf("left-groups %q, want %q", got, g)
		}

		if r := s.handle(wire.Request{Cmd: "leave", To: g}); !r.OK {
			t.Fatalf("retry: %+v", r)
		}
		if len(wa.left) != 1 || len(wa.deleted) != 1 || wa.deleted[0] != g {
			t.Fatalf("after retry left %v deleted %v", wa.left, wa.deleted)
		}
	})

	t.Run("retry after restart does not leave again", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		g := makeGroup(t, s, "@1")
		wa.mu.Lock()
		wa.deleteFails = 1
		wa.mu.Unlock()
		if r := s.handle(wire.Request{Cmd: "leave", To: g}); r.OK {
			t.Fatalf("leave with failed delete: %+v", r)
		}

		s2, wa2 := restartServer(t, dir)
		if r := s2.handle(wire.Request{Cmd: "leave", To: g}); !r.OK {
			t.Fatalf("retry after restart: %+v", r)
		}
		if len(wa2.left) != 0 {
			t.Fatalf("the retry left the group again: %v", wa2.left)
		}
		if len(wa2.deleted) != 1 || wa2.deleted[0] != g {
			t.Fatalf("deleted %v", wa2.deleted)
		}
	})

	t.Run("unsaved live list still allows the retry", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		g := makeGroup(t, s, "@1")
		// The live list cannot be written, so the group stays listed as live after the leave.
		if err := os.Mkdir(filepath.Join(dir, "groups.tmp"), 0700); err != nil {
			t.Fatal(err)
		}
		r := s.handle(wire.Request{Cmd: "leave", To: g})
		if r.OK {
			t.Fatalf("leave with unsaved state: %+v", r)
		}
		if got := leftGroups(t, dir); got != g {
			t.Fatalf("left-groups %q, want %q", got, g)
		}
		if set, _, _ := clienv.GroupsIn(s.dir); !set[g] {
			t.Fatal("the unsaved live list lost the group")
		}

		if err := os.Remove(filepath.Join(dir, "groups.tmp")); err != nil {
			t.Fatal(err)
		}
		if r := s.handle(wire.Request{Cmd: "leave", To: g}); !r.OK {
			t.Fatalf("retry: %+v", r)
		}
		if len(wa.left) != 1 || len(wa.deleted) != 1 {
			t.Fatalf("after retry left %v deleted %v", wa.left, wa.deleted)
		}
	})

	t.Run("unsaved left record sends no Leave", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		g := makeGroup(t, s, "@1")
		// The left record cannot be written, so the group must not be left yet: a leave whose
		// proof cannot be stored would have to be repeated after a restart.
		if err := os.Mkdir(filepath.Join(dir, "left-groups.tmp"), 0700); err != nil {
			t.Fatal(err)
		}
		if r := s.handle(wire.Request{Cmd: "leave", To: g}); r.OK {
			t.Fatalf("leave with unsaved record: %+v", r)
		}
		if len(wa.left) != 0 || len(wa.deleted) != 0 {
			t.Fatalf("left %v deleted %v", wa.left, wa.deleted)
		}
		if set, _, _ := clienv.GroupsIn(s.dir); !set[g] {
			t.Fatal("the group was dropped from the live list")
		}
		if got := leftGroups(t, dir); got != "" {
			t.Fatalf("left-groups %q", got)
		}

		if err := os.Remove(filepath.Join(dir, "left-groups.tmp")); err != nil {
			t.Fatal(err)
		}
		if r := s.handle(wire.Request{Cmd: "leave", To: g}); !r.OK {
			t.Fatalf("retry: %+v", r)
		}
		if len(wa.left) != 1 || len(wa.deleted) != 1 {
			t.Fatalf("after retry left %v deleted %v", wa.left, wa.deleted)
		}
	})

	t.Run("a failed Leave is left again on the retry", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		g := makeGroup(t, s, "@1")
		wa.leaveErr = true
		if r := s.handle(wire.Request{Cmd: "leave", To: g}); r.OK {
			t.Fatalf("leave that failed: %+v", r)
		}
		if len(wa.deleted) != 0 {
			t.Fatalf("deleted %v", wa.deleted)
		}
		if set, _, _ := clienv.GroupsIn(s.dir); !set[g] {
			t.Fatal("a failed leave dropped the group from the live list")
		}
		if got := leftGroups(t, dir); got != g {
			t.Fatalf("left-groups %q, want %q", got, g)
		}

		// The account still has the group, so the retry leaves it for real.
		wa.leaveErr = false
		if r := s.handle(wire.Request{Cmd: "leave", To: g}); !r.OK {
			t.Fatalf("retry: %+v", r)
		}
		if len(wa.left) != 1 || len(wa.deleted) != 1 {
			t.Fatalf("after retry left %v deleted %v", wa.left, wa.deleted)
		}
	})

	t.Run("community note survives a failed chat delete", func(t *testing.T) {
		s, wa, _ := newTestServer(t)
		s.handle(wire.Request{Cmd: "mkcommunity", Name: "Agents"})
		g := makeGroup(t, s, "@1")
		wa.groupErr = true  // the community unlink fails
		wa.deleteErr = true // and so does the chat delete
		r := s.handle(wire.Request{Cmd: "leave", To: g})
		if r.OK || !strings.Contains(r.Error, "chat is still on the phone") || !strings.Contains(r.Error, "community still lists it") {
			t.Fatalf("leave with both failures: %+v", r)
		}
	})

	t.Run("repeats after success are harmless", func(t *testing.T) {
		s, wa, _ := newTestServer(t)
		g := makeGroup(t, s, "@1")
		for i := range 2 {
			if r := s.handle(wire.Request{Cmd: "leave", To: g}); !r.OK {
				t.Fatalf("leave %d: %+v", i, r)
			}
		}
		if len(wa.left) != 1 {
			t.Fatalf("left %v", wa.left)
		}
		if len(wa.deleted) != 2 || wa.deleted[0] != g || wa.deleted[1] != g {
			t.Fatalf("deleted %v", wa.deleted)
		}
	})

	t.Run("unowned ids are never cleaned up", func(t *testing.T) {
		s, wa, _ := newTestServer(t)
		s.deleteAgain = 50 * time.Millisecond
		c := s.handle(wire.Request{Cmd: "mkcommunity", Name: "Agents"}).ID
		makeGroup(t, s, "@1")
		for _, id := range []string{"120363999999999999@g.us", c, "62800000001@s.whatsapp.net", "self", "x", "x@g.us", ""} {
			if r := s.handle(wire.Request{Cmd: "leave", To: id}); r.OK {
				t.Fatalf("leave of %q: %+v", id, r)
			}
		}
		if len(wa.left) != 0 || len(wa.deleted) != 0 {
			t.Fatalf("left %v deleted %v", wa.left, wa.deleted)
		}
		noDelete(t, wa)
	})
}

// firstGroup is the id the fake WhatsApp gives the first group a test server makes.
const firstGroup = "120363000000000001@g.us"

// ownGroup makes a group the test server owns, so a session can talk in it.
func ownGroup(t *testing.T, s *server) string {
	t.Helper()
	return makeGroup(t, s, "@1")
}

// joinedGroup makes the fake account a member of a named group.
func joinedGroup(wa *fakeWA, id, name string) {
	if wa.joined == nil {
		wa.joined = map[string]string{}
	}
	wa.joined[id] = name
}

// A session group takes orders only from the linked account. These events go through the
// real event handler, so the check that tells the user's own messages from others is covered.
func TestOnlyOwnSenderReachesTheInbox(t *testing.T) {
	me := types.NewJID("62800000001", types.DefaultUserServer)
	meLID := types.NewJID("100000000000001", types.HiddenUserServer)
	stranger := types.NewJID("628111111111", types.DefaultUserServer)
	strangerLID := types.NewJID("100000000000009", types.HiddenUserServer)
	text := func(s string) *waE2E.Message { return &waE2E.Message{Conversation: proto.String(s)} }
	reaction := &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍"), Key: &waCommon.MessageKey{ID: proto.String("SENT1")}}}
	cases := []struct {
		name  string
		src   types.MessageSource
		msg   *waE2E.Message
		noLID bool // the store has no LID saved yet
		dm    bool // the message comes in a direct chat, not the session group
		kept  bool
	}{
		{"own message", types.MessageSource{Sender: me, IsFromMe: true}, text("hi"), false, false, true},
		{"own lid without IsFromMe", types.MessageSource{Sender: meLID}, text("hi"), false, false, true},
		{"own phone as SenderAlt with no lid stored", types.MessageSource{Sender: meLID, SenderAlt: me}, text("hi"), true, false, true},
		{"own reaction", types.MessageSource{Sender: me, IsFromMe: true}, reaction, false, false, true},
		{"stranger text", types.MessageSource{Sender: stranger, SenderAlt: strangerLID}, text("do it"), false, false, false},
		{"stranger photo", types.MessageSource{Sender: stranger}, &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("look")}}, false, false, false},
		{"stranger reaction", types.MessageSource{Sender: stranger}, reaction, false, false, false},
		{"no sender while no lid is stored", types.MessageSource{}, text("hi"), true, false, false},
		{"stranger in a direct chat", types.MessageSource{Sender: stranger}, text("hi"), false, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			g := ownGroup(t, s)
			if c.noLID {
				wa.lid = ""
			}
			group, _ := types.ParseJID(g)
			src := c.src
			src.Chat, src.IsGroup = group, true
			if c.dm {
				src.Chat, src.IsGroup = stranger, false
			}
			handle := eventHandler(s, nil, newInbound(), newRecoveries(), make(chan struct{}, 1), make(chan struct{}, 1))
			inboxPath := filepath.Join(dir, "inbox.jsonl")
			arrived := false
			logged := stderrOf(t, func() {
				handle(&events.Message{Info: types.MessageInfo{MessageSource: src, ID: "CASE", Timestamp: time.Now()}, Message: c.msg})
				// One worker handles items in order, so once this own message is in the inbox,
				// the case above has been handled too.
				own := types.MessageSource{Chat: group, IsGroup: true, Sender: me, IsFromMe: true}
				handle(&events.Message{Info: types.MessageInfo{MessageSource: own, ID: "BARRIER", Timestamp: time.Now()}, Message: text("next")})
				for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
					if b, _ := os.ReadFile(inboxPath); strings.Contains(string(b), `"id":"BARRIER"`) {
						arrived = true
						return
					}
				}
			})
			if !arrived {
				t.Fatal("the user's own message never reached the inbox")
			}
			if got := strings.Contains(string(mustRead(t, inboxPath)), `"id":"CASE"`); got != c.kept {
				t.Fatalf("in the inbox: %v, want %v", got, c.kept)
			}
			wantLine := !c.kept && !c.dm
			if got := strings.Contains(logged, "walkie: dropped a message from another sender in "+g+` ("CASE")`); got != wantLine {
				t.Fatalf("drop line: %v, want %v; stderr %q", got, wantLine, logged)
			}
			if strings.Contains(logged, stranger.User) || strings.Contains(logged, "do it") {
				t.Fatalf("stderr names the sender or the text: %q", logged)
			}
		})
	}
}

// The drop comes before any download, the queue and a wake, so a stranger's "resume",
// photo, voice note, document or emoji does nothing at all.
func TestOtherSenderIsDroppedBeforeDownloadOrWake(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := makeGroup(t, s, "#1 • work")
	liveSession(t, dir, 1, g)
	stop := filepath.Join(dir, "sessions", "1", "stop")
	if err := os.WriteFile(stop, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var woke []int
	s.wake = func(n int) { woke = append(woke, n) }
	downloads := 0
	fetch := func(context.Context) ([]byte, error) { downloads++; return []byte("x"), nil }

	s.onMessage(wire.InMsg{Chat: g, ID: "WAKE", Text: "resume", Other: true})
	if len(woke) != 0 {
		t.Fatalf("a stranger woke session %v", woke)
	}
	os.Remove(stop)
	s.onMessage(wire.InMsg{Chat: g, ID: "TEXT", Text: "do it", Other: true})
	s.onMessage(wire.InMsg{Chat: g, ID: "PHOTO", Text: "look", Image: fetch, Other: true})
	s.onMessage(wire.InMsg{Chat: g, ID: "VOICE", Voice: fetch, Other: true})
	s.onMessage(wire.InMsg{Chat: g, ID: "DOC", Attachment: &wire.Attachment{Kind: "document", MIME: "text/plain"}, MediaSize: 1, Media: fetch, Other: true})
	s.onReaction(wire.InMsg{Chat: g, ID: "REACT", Text: "👍", Target: "SENT1", Other: true})
	// The sender's own client picks the id, so it must not be able to add lines to the log.
	logged := stderrOf(t, func() { s.onMessage(wire.InMsg{Chat: g, ID: "X\nwalkie: fake", Text: "hi", Other: true}) })
	if strings.Count(logged, "\n") != 1 {
		t.Fatalf("a sender's id split the drop line: %q", logged)
	}

	if downloads != 0 {
		t.Fatalf("downloaded %d files from a stranger", downloads)
	}
	if q := readQueue(t, dir, 1); len(q) != 0 {
		t.Fatalf("a stranger reached the queue: %+v", q)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl")); len(b) != 0 {
		t.Fatalf("a stranger reached the inbox: %s", b)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "media", "*")); len(m) != 0 {
		t.Fatalf("a stranger's file was saved: %v", m)
	}
}

// writePicture saves a small picture in the given format, so tests can send a real PNG or JPEG.
func writePicture(t *testing.T, path, format string, w, h int) {
	t.Helper()
	var b bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var err error
	if format == "png" {
		err = png.Encode(&b, img)
	} else {
		err = jpeg.Encode(&b, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writePNGHeader saves only a PNG's signature and header, which claims any size. Nothing past the
// header is there, so the claim costs nothing to write and fails a full decode.
func writePNGHeader(t *testing.T, path string, w, h uint32) {
	t.Helper()
	ihdr := make([]byte, 17)
	copy(ihdr, "IHDR")
	binary.BigEndian.PutUint32(ihdr[4:], w)
	binary.BigEndian.PutUint32(ihdr[8:], h)
	ihdr[12], ihdr[13] = 8, 6 // 8 bits a channel, red green blue and alpha
	b := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0d")
	b = append(b, ihdr...)
	b = binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(ihdr))
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// idCheckWA notes whether a picture's id was already in the session's sent-ids when the upload
// began. When remove is set it deletes that file first, as if someone took it away mid-send.
type idCheckWA struct {
	*fakeWA
	idsFile string
	listed  bool
	remove  string
}

func (w *idCheckWA) SendImage(ctx context.Context, to string, pic wire.Picture, caption string, up whatsmeow.UploadResponse, id string) (string, error) {
	if w.remove != "" {
		os.Remove(w.remove)
	}
	b, _ := os.ReadFile(w.idsFile)
	w.listed = id != "" && strings.Contains(string(b), id)
	return w.fakeWA.SendImage(ctx, to, pic, caption, up, id)
}

func TestSendImageListsItsIDBeforeTheUpload(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := makeGroup(t, s, "CC - task")
	d := filepath.Join(dir, "sessions", "1")
	os.MkdirAll(d, 0o700)
	os.WriteFile(filepath.Join(d, "group"), []byte(g), 0o600)
	pic := filepath.Join(dir, "shot.png")
	writePicture(t, pic, "png", 3, 2)
	want, _ := os.ReadFile(pic)
	// The file is gone by the time the upload starts: the bytes checked are the bytes sent.
	w := &idCheckWA{fakeWA: wa, idsFile: filepath.Join(d, "sent-ids"), remove: pic}
	s.wa = w
	r := s.handle(wire.Request{Cmd: "sendimage", To: g, File: pic})
	if !r.OK || r.ID == "" {
		t.Fatalf("sendimage: %+v", r)
	}
	if !w.listed {
		t.Fatal("the picture's id was not in sent-ids when the upload began, so its echo would be an ORDER")
	}
	if len(wa.sent) != 1 || wa.sent[0] != "image "+g+" image/png 3x2" {
		t.Fatalf("sent = %v", wa.sent)
	}
	if len(wa.images) != 1 || !bytes.Equal(wa.images[0], want) {
		t.Fatal("the upload did not get the bytes that were checked")
	}
	// A document id is listed before the send too, or its echo would be an ORDER.
	doc := filepath.Join(dir, "note.md")
	os.WriteFile(doc, []byte("x"), 0o600)
	listed, limited := false, false
	s.wa = &fileHookWA{fakeWA: wa, onSend: func(id string) {
		b, _ := os.ReadFile(filepath.Join(d, "sent-ids"))
		listed = id != "" && strings.Contains(string(b), id)
	}, onUpload: func(ctx context.Context) {
		_, limited = ctx.Deadline()
	}}
	if r := s.handle(wire.Request{Cmd: "senddoc", To: g, File: doc}); !r.OK || !listed {
		t.Fatalf("senddoc %+v, id listed %v", r, listed)
	}
	// An upload that hangs would hold every send queued behind it.
	if !limited {
		t.Fatal("the upload had no time limit")
	}
}

func TestSendImageRefusesWithNothingUploaded(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := makeGroup(t, s, "@1")
	pic := filepath.Join(dir, "shot.png")
	writePicture(t, pic, "png", 3, 2)
	full, _ := os.ReadFile(pic)
	cut := filepath.Join(dir, "cut.png")
	os.WriteFile(cut, full[:len(full)-12], 0o600)
	// Opening a pipe waits for a writer forever, so it must be refused before any open.
	pipe := filepath.Join(dir, "pipe.png")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(dir, "note.png")
	os.WriteFile(note, []byte("hello"), 0o600)
	missing := filepath.Join(dir, "missing.png")
	huge := filepath.Join(dir, "huge.png")
	writePNGHeader(t, huge, 20000, 20000)
	for _, c := range []struct{ to, file, want string }{
		{g, note, "NOT SENT: " + note + " is not a PNG or JPEG picture"},
		{g, huge, "NOT SENT: " + huge + " is over 50 megapixels; send it with --doc"},
		{g, cut, "NOT SENT: " + cut + " is not a PNG or JPEG picture"},
		{g, missing, "NOT SENT: cannot read " + missing},
		{g, dir, "NOT SENT: cannot read " + dir},
		{g, pipe, "NOT SENT: cannot read " + pipe},
		{"self", pic, "NOT SENT: target not allowed"},
		{"62800000001@s.whatsapp.net", pic, "NOT SENT: target not allowed"},
		{"628111111111@s.whatsapp.net", pic, "NOT SENT: target not allowed"},
	} {
		if r := s.handle(wire.Request{Cmd: "sendimage", To: c.to, File: c.file}); r.OK || r.Error != c.want {
			t.Errorf("sendimage %s to %s: %+v, want %q", filepath.Base(c.file), c.to, r, c.want)
		}
	}
	if len(wa.sent) != 0 {
		t.Fatalf("a refused picture went out: %v", wa.sent)
	}
	// The refusals used no rate-limit slot, so a full burst of ten still goes out.
	for i := 0; i < 10; i++ {
		if r := s.handle(wire.Request{Cmd: "sendimage", To: g, File: pic}); !r.OK {
			t.Fatalf("send %d after the refusals: %+v", i+1, r)
		}
	}
}

// progressSend is what walkie send asks the daemon for: a text that moves the 💭, and closes
// the open orders when part is "done" or "ask".
func progressSend(to, text, part string) wire.Request {
	parts := map[string]string{"progress": "move"}
	if part != "" {
		parts["close"] = part
	}
	return wire.Request{Cmd: "send", To: to, Text: text, Parts: parts}
}

func TestProgressSendMovesThinkingToTheSentMessage(t *testing.T) {
	s, wa, _, group := openTwo(t)
	// A walkie notice has no progress part, and a send WhatsApp refused never went out. Neither
	// moves a reaction.
	if r := s.handle(wire.Request{Cmd: "send", To: group, Text: "*walkie:* a notice"}); !r.OK {
		t.Fatalf("notice %+v", r)
	}
	wa.mu.Lock()
	wa.sendErr = errors.New("refused")
	wa.mu.Unlock()
	for _, part := range []string{"", "done"} {
		if r := s.handle(progressSend(group, "answer", part)); r.OK || !strings.HasPrefix(r.Error, "NOT SENT") {
			t.Fatalf("refused send %q: %+v, want NOT SENT", part, r)
		}
	}
	if r := quietReactions(t, wa, 0); len(r) != 0 {
		t.Fatalf("reactions %q, want none yet", r)
	}
	// The refused closing send already named its quote, so the list starts again here.
	wa.mu.Lock()
	wa.sendErr, wa.quotes = nil, nil
	wa.mu.Unlock()
	got := s.handle(progressSend(group, "working on it", ""))
	if !got.OK {
		t.Fatalf("send %+v", got)
	}
	want := []string{group + " O1 ", group + " O2 ", group + " " + got.ID + " 💭"}
	if r := quietReactions(t, wa, 3); !slices.Equal(r, want) {
		t.Fatalf("reactions %q, want %q", r, want)
	}
	if len(wa.quotes) != 0 {
		t.Fatalf("quotes %+v, a plain send quoted an order", wa.quotes)
	}
}

func TestProgressAnswerQuotesTheOrderAndClosesOnItself(t *testing.T) {
	s, wa, _, group := openTwo(t)
	first := s.handle(progressSend(group, "working", ""))
	reactionsSoon(t, wa, 3)
	clearReactions(wa)
	done := s.handle(progressSend(group, "all done", "done"))
	if !done.OK {
		t.Fatalf("send %+v", done)
	}
	want := []string{group + " " + first.ID + " ", group + " " + done.ID + " ✅"}
	if r := quietReactions(t, wa, 2); !slices.Equal(r, want) {
		t.Fatalf("reactions %q, want %q", r, want)
	}
	if len(wa.quotes) != 1 || wa.quotes[0].ID != "O2" {
		t.Fatalf("quotes %+v, want the newest order O2", wa.quotes)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 0 {
		t.Fatalf("still open %+v", open)
	}
}

// hangingSend runs r against a WhatsApp that never answers, so the send may have gone out.
func hangingSend(t *testing.T, s *server, wa *fakeWA, r wire.Request) daemonapi.Response {
	t.Helper()
	old := sendBudget
	sendBudget = 0
	t.Cleanup(func() { sendBudget = old })
	wa.hang = true
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	got := s.handleCtx(ctx, r)
	wa.hang = false
	if got.ID == "" || !strings.Contains(got.Error, "may have gone out") {
		t.Fatalf("send %+v", got)
	}
	return got
}

// useFastWorkerWait waits out any worker deadline at once and moves the clock by the wait, so a
// test sees the same order of events without spending the delay.
func useFastWorkerWait(t *testing.T) {
	t.Helper()
	oldNow, oldSleep := wsops.WorkerNow, wsops.SleepWorkerWait
	current := time.Now()
	wsops.WorkerNow = func() time.Time { return current }
	wsops.SleepWorkerWait = func(_ context.Context, d time.Duration) bool {
		current = current.Add(d)
		return true
	}
	t.Cleanup(func() { wsops.WorkerNow, wsops.SleepWorkerWait = oldNow, oldSleep })
}

// markunread takes the same targets as send: a walkie group, or a bound Announcement. A
// message the dispatcher sends there must show as new on the phone too.
func TestMarkUnreadTargets(t *testing.T) {
	const announce = "120363000000000003@g.us"
	t.Run("a bound Announcement is marked", func(t *testing.T) {
		s, wa, _, _ := announcementRig(t)
		if r := s.handle(wire.Request{Cmd: "markunread", To: announce, Text: "m1"}); !r.OK {
			t.Fatalf("mark on the Announcement: %+v", r)
		}
		select {
		case got := <-wa.marks:
			if got != announce+" m1" {
				t.Fatalf("marked %q", got)
			}
		default:
			t.Fatal("the Announcement was not marked")
		}
	})
	refused := map[string]func(t *testing.T, s *server, dir string, ws workspaces.Workspace) string{
		"an unknown chat": func(*testing.T, *server, string, workspaces.Workspace) string { return "120363999999999999@g.us" },
		"an Announcement with no dispatcher binding": func(t *testing.T, _ *server, dir string, ws workspaces.Workspace) string {
			ws.DispatcherSession = 0
			if err := workspaces.SaveIn(dir, ws); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, "sessions", "2", "role")); err != nil {
				t.Fatal(err)
			}
			return announce
		},
	}
	for name, target := range refused {
		t.Run(name+" is refused", func(t *testing.T) {
			s, _, dir, ws := announcementRig(t)
			to := target(t, s, dir, ws)
			if r := s.handle(wire.Request{Cmd: "markunread", To: to, Text: "m1"}); r.OK || r.Error != "not a group walkie made" {
				t.Fatalf("mark on %s: %+v", to, r)
			}
		})
	}
	t.Run("an own group is marked, other chats are refused, a failed mark is told", func(t *testing.T) {
		s, wa, _ := newTestServer(t)
		g := makeGroup(t, s, "CC - x")
		if r := s.handle(wire.Request{Cmd: "markunread", To: g}); !r.OK {
			t.Fatalf("markunread own group: %+v", r)
		}
		if m := nextMark(t, wa); m != g+" " {
			t.Fatalf("unread mark %q", m)
		}
		for _, to := range []string{"self", "628111111111@s.whatsapp.net"} {
			if r := s.handle(wire.Request{Cmd: "markunread", To: to}); r.OK || r.Error != "not a group walkie made" {
				t.Fatalf("markunread %q: %+v", to, r)
			}
		}
		wa.failNextMark()
		if r := s.handle(wire.Request{Cmd: "markunread", To: g, Text: "MSG2"}); r.OK || r.Error != "mark refused" {
			t.Fatalf("failed mark: %+v", r)
		}
	})
}

// sparseFile makes a file of the given size without writing the bytes.
func sparseFile(t *testing.T, path string, size int64) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

func TestSendDocSizeCap(t *testing.T) {
	const mib = 1 << 20
	s, wa, dir := newTestServer(t)
	ownGroup(t, s)
	for _, c := range []struct {
		name string
		size int64
		ok   bool
	}{{"exact.bin", 100 * mib, true}, {"over.bin", 101 * mib, false}, {"one-over.bin", 100*mib + 1, false}} {
		path := filepath.Join(dir, c.name)
		sparseFile(t, path, c.size)
		if !c.ok {
			// No read rights: a size check that runs after the open would say "cannot read".
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
		}
		got := s.handle(wire.Request{Cmd: "senddoc", To: firstGroup, File: path})
		want := "NOT SENT: " + path + " is over 100 MiB"
		switch {
		case c.ok && !got.OK:
			t.Errorf("%s: %+v, want it sent", c.name, got)
		case !c.ok && (got.OK || got.Error != want):
			t.Errorf("%s: %+v, want %q", c.name, got, want)
		}
	}
	if len(wa.sent) != 1 {
		t.Fatalf("sent %v, want only the file at the cap", wa.sent)
	}
	// A document that is not there is refused before anything can be queued, even with no limit slot.
	s.limit = delivery.NewLimiter(0, 0, 0)
	got := s.handle(wire.Request{Cmd: "senddoc", To: firstGroup, File: filepath.Join(dir, "missing.md")})
	if got.OK || !strings.HasPrefix(got.Error, "NOT SENT: cannot read") || s.out.Count(firstGroup) != 0 {
		t.Fatalf("missing doc: %+v, queued %d", got, s.out.Count(firstGroup))
	}
}

// fileHookWA runs a hook inside the upload and another inside the message send, so a test can
// look at the daemon while it is busy with a file.
type fileHookWA struct {
	*fakeWA
	onUpload func(ctx context.Context)
	onSend   func(id string)
}

func (w *fileHookWA) Upload(ctx context.Context, data []byte, kind whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	if w.onUpload != nil {
		w.onUpload(ctx)
	}
	return w.fakeWA.Upload(ctx, data, kind)
}

func (w *fileHookWA) SendDoc(ctx context.Context, to, name, mime, caption string, up whatsmeow.UploadResponse, id string) (string, error) {
	if w.onSend != nil {
		w.onSend(id)
	}
	return w.fakeWA.SendDoc(ctx, to, name, mime, caption, up, id)
}

// A send the daemon refuses for its link says how the link stands, with the same words the
// status command uses, so the CLI needs no status request of its own.
func TestSendRefusalCarriesLinkStatus(t *testing.T) {
	states := []struct {
		name, status string
		arrange      func(*server, *fakeWA)
	}{
		{"unlinked", "unlinked", func(_ *server, wa *fakeWA) { wa.user = "" }},
		{"wrong account", "wrongaccount", func(s *server, _ *fakeWA) {
			s.mu.Lock()
			s.wrong = true
			s.mu.Unlock()
		}},
	}
	for _, st := range states {
		for _, cmd := range []string{"send", "senddoc", "sendimage"} {
			for _, uploadFails := range []bool{false, true} {
				if cmd == "send" && uploadFails {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/uploadFails=%v", st.name, cmd, uploadFails), func(t *testing.T) {
					s, wa, dir := newTestServer(t)
					group := ownGroup(t, s)
					file := filepath.Join(dir, "pic.png")
					writePicture(t, file, "png", 3, 2)
					st.arrange(s, wa)
					if uploadFails {
						// An unlinked client cannot upload; the answer must still name the link.
						wa.uploadErr = errors.New("client is not logged in")
					}
					got := s.handle(wire.Request{Cmd: cmd, To: group, Text: "hi", File: file})
					if got.OK || got.Status != st.status || got.Error != "NOT SENT: linked to another account" {
						t.Fatalf("%s: %+v, want a refusal with status %q", cmd, got, st.status)
					}
					if asked := s.handle(wire.Request{Cmd: "status"}); asked.Status != st.status {
						t.Fatalf("status says %q but the send said %q", asked.Status, st.status)
					}
					if len(wa.sent) != 0 {
						t.Fatalf("a refused send put %q on the wire", wa.sent)
					}
				})
			}
		}
	}
}
