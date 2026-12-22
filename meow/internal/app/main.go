// Package app is the walkie daemon: it links to WhatsApp as a linked device and serves the
// walkie commands over a local socket. It sends only to the linked account and the groups it
// made, and keeps only messages from those chats. The root main.go hands ServeMain to the
// command line in package cmdline.
package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"

	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/outbound"
	"walkie/internal/platform"
	"walkie/internal/queue"
	"walkie/internal/upkeep"
	"walkie/internal/watching"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
	"walkie/internal/wsops"
)

// realWA is the live WhatsApp client. rec carries recovery answers from the event handler.
// fills remembers which collections a fill from the server failed for in this run.
type realWA struct {
	cli   *whatsmeow.Client
	rec   *recoveries
	fills *whatsapp.FillMarks
}

// NewID asks the client, which mixes in the account once it is logged in. Before a login it
// still returns a random id, and a nil client is safe too, so no caller needs a connection first.
func (w realWA) NewID() string { return string(w.cli.GenerateMessageID()) }

// Connected waits for the login, not only the socket: right after a start or a wake the socket
// is up a moment before WhatsApp takes sends.
func (w realWA) Connected() bool { return w.cli.IsLoggedIn() }

func (w realWA) Self() (string, string) {
	id := w.cli.Store.ID
	if id == nil {
		return "", ""
	}
	return id.ToNonAD().String(), w.cli.Store.GetLID().ToNonAD().String()
}

func (w realWA) SendText(ctx context.Context, to, text string) (string, error) {
	return w.SendTextID(ctx, to, text, "")
}

func (w realWA) SendTextID(ctx context.Context, to, text, id string) (string, error) {
	jid, err := types.ParseJID(to)
	if err != nil {
		return "", err
	}
	resp, err := w.cli.SendMessage(ctx, jid, &waE2E.Message{Conversation: proto.String(text)}, whatsmeow.SendRequestExtra{ID: types.MessageID(id)})
	return resp.ID, err
}

func (w realWA) PinMessage(ctx context.Context, to, msgID, id string) error {
	jid, err := types.ParseJID(to)
	if err != nil {
		return err
	}
	self, _ := w.Self()
	_, err = w.cli.SendMessage(ctx, jid, repoPinMessage(jid, self, msgID), whatsmeow.SendRequestExtra{ID: types.MessageID(id)})
	return err
}

// UnpinMessage takes one pin down for everyone. It is the pin message again with the unpin
// type, and WhatsApp wants no duration on it.
func (w realWA) UnpinMessage(ctx context.Context, to, msgID, id string) error {
	jid, err := types.ParseJID(to)
	if err != nil {
		return err
	}
	self, _ := w.Self()
	msg := repoPinMessage(jid, self, msgID)
	msg.PinInChatMessage.Type = waE2E.PinInChatMessage_UNPIN_FOR_ALL.Enum()
	msg.MessageContextInfo = nil
	_, err = w.cli.SendMessage(ctx, jid, msg, whatsmeow.SendRequestExtra{ID: types.MessageID(id)})
	return err
}

// repoPinMessage pins one message for everyone. WhatsApp unpins it after the duration it carries,
// and 30 days is the longest it offers, so an intro stays up as long as WhatsApp allows.
func repoPinMessage(jid types.JID, self, msgID string) *waE2E.Message {
	return &waE2E.Message{
		PinInChatMessage: &waE2E.PinInChatMessage{
			Key:  &waCommon.MessageKey{RemoteJID: proto.String(jid.String()), FromMe: proto.Bool(true), ID: proto.String(msgID), Participant: proto.String(self)},
			Type: waE2E.PinInChatMessage_PIN_FOR_ALL.Enum(), SenderTimestampMS: proto.Int64(time.Now().UnixMilli()),
		},
		MessageContextInfo: &waE2E.MessageContextInfo{MessageAddOnDurationInSecs: proto.Uint32(30 * 24 * 60 * 60)},
	}
}

// Upload puts the bytes on WhatsApp's servers and sends no message. The daemon runs it with no
// lock held, since a big file takes a long time.
func (w realWA) Upload(ctx context.Context, data []byte, kind whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	return w.cli.Upload(ctx, data, kind)
}

// SendDoc sends the message for a document that is already uploaded, with the id the daemon
// already listed, so its echo is known as the session's own.
func (w realWA) SendDoc(ctx context.Context, to, name, mime, caption string, up whatsmeow.UploadResponse, id string) (string, error) {
	jid, err := types.ParseJID(to)
	if err != nil {
		return "", err
	}
	msg := &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath), MediaKey: up.MediaKey,
		FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: proto.Uint64(up.FileLength),
		Mimetype: proto.String(mime), FileName: proto.String(name),
		Title: proto.String(name),
	}}
	// An empty caption stays unset, so the file shows no empty caption line.
	if caption != "" {
		msg.DocumentMessage.Caption = proto.String(caption)
	}
	resp, err := w.cli.SendMessage(ctx, jid, msg, whatsmeow.SendRequestExtra{ID: types.MessageID(id)})
	return resp.ID, err
}

// SendImage sends the message for a picture that is already uploaded and shows in the chat,
// with the id the daemon already listed, so its echo is known as the session's own. The bytes
// uploaded are the ones the daemon checked, so a file changed in between cannot slip through.
func (w realWA) SendImage(ctx context.Context, to string, pic wire.Picture, caption string, up whatsmeow.UploadResponse, id string) (string, error) {
	jid, err := types.ParseJID(to)
	if err != nil {
		return "", err
	}
	msg := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath), MediaKey: up.MediaKey,
		FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: proto.Uint64(up.FileLength),
		Mimetype: proto.String(pic.Mime), Width: proto.Uint32(uint32(pic.Width)), Height: proto.Uint32(uint32(pic.Height)),
	}}
	if caption != "" {
		msg.ImageMessage.Caption = proto.String(caption)
	}
	resp, err := w.cli.SendMessage(ctx, jid, msg, whatsmeow.SendRequestExtra{ID: types.MessageID(id)})
	return resp.ID, err
}

// communityNode is the create request WhatsApp accepts for a community: a description and a
// parent, nothing else. whatsmeow's CreateGroup adds ephemeral, member_add_mode and
// membership_approval_mode, and WhatsApp answers that with 400 for a community.
func communityNode(name string) waBinary.Node {
	return waBinary.Node{Tag: "create", Attrs: waBinary.Attrs{"subject": name}, Content: []waBinary.Node{
		{Tag: "description", Attrs: waBinary.Attrs{"id": strconv.FormatInt(time.Now().UnixNano(), 16)},
			Content: []waBinary.Node{{Tag: "body", Content: []byte("Claude sessions")}}},
		{Tag: "parent", Attrs: waBinary.Attrs{"default_membership_approval_mode": "request_required"}},
	}}
}

// groupReq is the request for a session group. The invite link travels through the public
// ntfy topic, so a stranger with it may only ask to join, never walk in: approval is set at
// creation, so there is no moment without it.
func groupReq(name, parent string) (whatsmeow.ReqCreateGroup, error) {
	req := whatsmeow.ReqCreateGroup{Name: name}
	req.IsJoinApprovalRequired = true
	if parent != "" {
		p, err := types.ParseJID(parent)
		if err != nil {
			return req, err
		}
		req.LinkedParentJID = p
	}
	return req, nil
}

func (w realWA) MakeGroup(ctx context.Context, name, parent string, community bool) (string, error) {
	if community {
		//lint:ignore SA1019 whatsmeow has no public call that makes a community, so walkie sends the request itself.
		resp, err := w.cli.DangerousInternals().SendGroupIQ(ctx, "set", types.GroupServerJID, communityNode(name))
		if err != nil {
			return "", err
		}
		g, ok := resp.GetOptionalChildByTag("group")
		id := g.AttrGetter().OptionalString("id")
		if !ok || id == "" {
			return "", fmt.Errorf("no group id in the answer to create community")
		}
		return id + "@g.us", nil
	}
	req, err := groupReq(name, parent)
	if err != nil {
		return "", err
	}
	info, err := w.cli.CreateGroup(ctx, req)
	if err != nil {
		return "", err
	}
	return info.JID.String(), nil
}

// SubGroups lists the groups inside one community, by id. Provisioning reads it to find the
// Announcement subgroup WhatsApp made for a new community.
func (w realWA) SubGroups(ctx context.Context, community string) ([]string, error) {
	j, err := types.ParseJID(community)
	if err != nil {
		return nil, err
	}
	targets, err := w.cli.GetSubGroups(ctx, j)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(targets))
	for _, target := range targets {
		ids = append(ids, target.JID.String())
	}
	return ids, nil
}

// GroupFacts is what WhatsApp reports about one group: its name, the community it hangs
// under, and whether it is that community's default subgroup.
func (w realWA) GroupFacts(ctx context.Context, jid string) (wsops.GroupFacts, error) {
	j, err := types.ParseJID(jid)
	if err != nil {
		return wsops.GroupFacts{}, err
	}
	info, err := w.cli.GetGroupInfo(ctx, j)
	if err != nil {
		return wsops.GroupFacts{}, err
	}
	return wsops.GroupFacts{Name: info.Name, Parent: info.LinkedParentJID.String(), Default: info.IsDefaultSubGroup, Topic: info.Topic, Owner: info.OwnerJID.ToNonAD().String(), OwnerPN: info.OwnerPN.ToNonAD().String()}, nil
}

// SendTextSecret sends text with the message secret WhatsApp wants before it offers the
// reaction UI on an Announcement message. The SDK stores that secret with the outgoing id, so a
// reaction that arrives later can be decoded.
func (w realWA) SendTextSecret(ctx context.Context, to, text, id string, secret []byte) (string, error) {
	jid, err := types.ParseJID(to)
	if err != nil {
		return "", err
	}
	msg := &waE2E.Message{
		Conversation:       proto.String(text),
		MessageContextInfo: &waE2E.MessageContextInfo{MessageSecret: secret},
	}
	resp, err := w.cli.SendMessage(ctx, jid, msg, whatsmeow.SendRequestExtra{ID: types.MessageID(id)})
	return resp.ID, err
}

func (w realWA) SendReaction(ctx context.Context, chat, target, emoji, id string) error {
	jid, err := types.ParseJID(chat)
	if err != nil {
		return err
	}
	own := w.cli.Store.GetJID().ToNonAD()
	_, err = w.cli.SendMessage(ctx, jid, w.cli.BuildReaction(jid, own, types.MessageID(target), emoji), whatsmeow.SendRequestExtra{ID: types.MessageID(id)})
	return err
}

// SendTextQuote sends text as a reply. The quote carries the earlier message's id, its text
// and who wrote it, which is all the phone needs to draw the quoted bubble.
func (w realWA) SendTextQuote(ctx context.Context, to, text, id string, q wire.QuoteRef, secret []byte) (string, error) {
	jid, err := types.ParseJID(to)
	if err != nil {
		return "", err
	}
	ctxInfo := &waE2E.ContextInfo{
		StanzaID:      proto.String(q.ID),
		QuotedMessage: &waE2E.Message{Conversation: proto.String(q.Text)},
	}
	if q.Sender != "" {
		ctxInfo.Participant = proto.String(q.Sender)
	}
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(text), ContextInfo: ctxInfo}}
	if secret != nil {
		msg.MessageContextInfo = &waE2E.MessageContextInfo{MessageSecret: secret}
	}
	resp, err := w.cli.SendMessage(ctx, jid, msg, whatsmeow.SendRequestExtra{ID: types.MessageID(id)})
	return resp.ID, err
}

func (w realWA) Leave(ctx context.Context, jid string) error {
	j, err := types.ParseJID(jid)
	if err != nil {
		return err
	}
	return w.cli.LeaveGroup(ctx, j)
}

func (w realWA) UnlinkGroup(ctx context.Context, parent, jid string) error {
	p, err := types.ParseJID(parent)
	if err != nil {
		return err
	}
	j, err := types.ParseJID(jid)
	if err != nil {
		return err
	}
	return w.cli.UnlinkGroup(ctx, p, j)
}

func (w realWA) Unlink() error { return w.cli.Logout(context.Background()) }

// DeleteChat removes a chat from the account's chat list; the change syncs to the phone.
func (w realWA) DeleteChat(ctx context.Context, jid string) error {
	j, err := types.ParseJID(jid)
	if err != nil {
		return err
	}
	patch := appstate.BuildDeleteChat(j, time.Time{}, nil, true)
	return sendWithRecovery(ctx, patch.Type, func() error { return w.cli.SendAppState(ctx, patch) }, w.askForWrite, w.localVersion, w.fill)
}

// ClearChat empties a chat on every device of the account and keeps it in the chat list.
func (w realWA) ClearChat(ctx context.Context, jid string) error {
	wait, at := clearWait(time.Now())
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
	}
	patch, err := clearPatch(jid, at)
	if err != nil {
		return err
	}
	return sendWithRecovery(ctx, patch.Type, func() error { return w.cli.SendAppState(ctx, patch) }, w.askForWrite, w.localVersion, w.fill)
}

// clearWait says how long to wait before a clear, and the time the clear names. The clear
// names whole seconds, and the phone keeps a message from the same second, such as the /exit
// that started a park. Waiting for the next whole second makes every earlier message older.
func clearWait(now time.Time) (time.Duration, time.Time) {
	at := now.Truncate(time.Second).Add(time.Second)
	return at.Sub(now), at
}

// clearPatch builds the clear chat change. whatsmeow knows its index but has no builder, so
// this follows what WhatsApp Web sends: the index is the chat, then "1" to clear starred
// messages too, then "0" to keep media files on the phone.
func clearPatch(jid string, at time.Time) (appstate.PatchInfo, error) {
	j, err := types.ParseJID(jid)
	if err != nil {
		return appstate.PatchInfo{}, err
	}
	return appstate.PatchInfo{
		Type: appstate.WAPatchRegularHigh,
		Mutations: []appstate.MutationInfo{{
			Index:   []string{appstate.IndexClearChat, j.String(), "1", "0"},
			Version: 6,
			Value: &waSyncAction.SyncActionValue{
				ClearChatAction: &waSyncAction.ClearChatAction{
					MessageRange: &waSyncAction.SyncActionMessageRange{LastMessageTimestamp: proto.Int64(at.Unix())},
				},
			},
		}},
	}, nil
}

// recoverWait is how long a recovery waits for the phone's answer.
const recoverWait = 15 * time.Second

// Recover asks the phone for a fresh copy of one app state collection and waits for it. The
// answer arrives as an AppStateSyncComplete event, which ServeMain hands to w.rec. The daemon
// request recover uses it, so it asks even while writes wait between asks.
func (w realWA) Recover(ctx context.Context, name appstate.WAPatchName) error {
	return w.askPhone(ctx, name, w.rec.wait)
}

// askForWrite is Recover for a write: while the phone owes an answer for the collection, it
// returns recoveryWaits and sends nothing, so failed writes do not flood the phone (BUG-0109).
func (w realWA) askForWrite(ctx context.Context, name appstate.WAPatchName) error {
	return w.askPhone(ctx, name, w.rec.ask)
}

// askPhone sends the recovery request through how and gives the phone recoverWait to answer.
func (w realWA) askPhone(ctx context.Context, name appstate.WAPatchName, how func(context.Context, appstate.WAPatchName, func() error) error) error {
	ctx, cancel := context.WithTimeout(ctx, recoverWait)
	defer cancel()
	return how(ctx, name, func() error {
		_, err := w.cli.SendPeerMessage(ctx, whatsmeow.BuildAppStateRecoveryRequest(name))
		return err
	})
}

// localVersion reads the version of one collection from the local store, the same version
// whatsmeow builds the next write on. Only the number is read, never the hash.
func (w realWA) localVersion(ctx context.Context, name appstate.WAPatchName) (uint64, error) {
	v, _, err := w.cli.Store.AppState.GetAppStateVersion(ctx, string(name))
	return v, err
}

// fill rebuilds an empty collection from the server copy (BUG-0111). It runs only within the
// request's own time. Store writes share one database transaction: the event buffer store is
// the same database as the app state store, and its transaction helper is the one whatsmeow
// gives to callers.
func (w realWA) fill(ctx context.Context, name appstate.WAPatchName) error {
	return w.fills.Once(ctx, name, func(ctx context.Context) error {
		return whatsapp.FillCollection(ctx, name, whatsapp.FillDeps{
			//lint:ignore SA1019 whatsmeow has no public call that fetches app state patches without applying them.
			Fetch: w.cli.DangerousInternals().FetchAppStatePatches,
			Keys:  w.cli.Store.AppStateKeys,
			// fullSync is false, so whatsmeow deletes nothing first; it takes its own lock.
			Own: func(ctx context.Context, n appstate.WAPatchName) error {
				return w.cli.FetchAppState(ctx, n, false, false)
			},
			Store: w.cli.Store.AppState,
			Txn:   w.cli.Store.EventBuffer.DoDecryptionTxn,
		})
	})
}

// recoverySteps are the waits before a write asks the phone again, after one, two, three and
// then any more asks in a row that got no answer. The phone often answers late or not at all,
// and asking again at once only adds to its pile.
var recoverySteps = []time.Duration{5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 6 * time.Hour}

// recoveries lets a Recover call wait for the phone's answer for its own collection. It also
// keeps, per collection and in memory only, how many asks in a row got no answer and when a
// write may ask again.
type recoveries struct {
	mu         sync.Mutex
	waiting    map[appstate.WAPatchName][]chan struct{}
	unanswered map[appstate.WAPatchName]int
	nextAsk    map[appstate.WAPatchName]time.Time
	// now is the clock, so a test can move time without sleeping.
	now func() time.Time
}

func newRecoveries() *recoveries {
	return &recoveries{
		waiting:    map[appstate.WAPatchName][]chan struct{}{},
		unanswered: map[appstate.WAPatchName]int{},
		nextAsk:    map[appstate.WAPatchName]time.Time{},
		now:        time.Now,
	}
}

// recoveryWaits says a write sent no recovery request, since its collection still waits.
type recoveryWaits struct{ until time.Time }

func (e recoveryWaits) Error() string {
	return "the phone left the last recovery unanswered; next ask after " + e.until.Local().Format("15:04")
}

// ask is wait for a write: it sends nothing while the collection waits. One collection's wait
// never holds back another.
func (r *recoveries) ask(ctx context.Context, name appstate.WAPatchName, request func() error) error {
	r.mu.Lock()
	next := r.nextAsk[name]
	r.mu.Unlock()
	if r.now().Before(next) {
		return recoveryWaits{until: next}
	}
	return r.wait(ctx, name, request)
}

// missed counts one more ask the phone left unanswered and sets when a write may ask again.
func (r *recoveries) missed(name appstate.WAPatchName) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unanswered[name]++
	step := recoverySteps[min(r.unanswered[name], len(recoverySteps))-1]
	r.nextAsk[name] = r.now().Add(step)
}

// wait sends the request, then waits until done is called for name or ctx ends. An ask that
// went out and got no answer in time makes later writes wait; one that could not be sent
// does not, since the phone never saw it.
func (r *recoveries) wait(ctx context.Context, name appstate.WAPatchName, request func() error) error {
	ch := make(chan struct{})
	r.mu.Lock()
	r.waiting[name] = append(r.waiting[name], ch)
	r.mu.Unlock()
	// The answer can come fast, so the waiter is listed before the request goes out.
	if err := request(); err != nil {
		r.drop(name, ch)
		return err
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		r.drop(name, ch)
		// The answer and the end of the wait can come at the same moment. An answer is an answer.
		select {
		case <-ch:
			return nil
		default:
		}
		r.missed(name)
		return ctx.Err()
	}
}

func (r *recoveries) drop(name appstate.WAPatchName, ch chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.waiting[name]
	for i, c := range list {
		if c == ch {
			r.waiting[name] = append(list[:i:i], list[i+1:]...)
			return
		}
	}
}

// done ends every wait for name: the phone's recovery for that collection was applied. A late
// answer lands here too, so it also ends the wait between asks and the count of misses.
func (r *recoveries) done(name appstate.WAPatchName) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.unanswered, name)
	delete(r.nextAsk, name)
	for _, ch := range r.waiting[name] {
		close(ch)
	}
	delete(r.waiting, name)
}

// inbound hands events to one worker goroutine, in arrival order. whatsmeow runs its event
// handlers one at a time, and the phone's recovery answer waits behind them; a request holds
// s.mu through a recovery wait, so a handler that took s.mu itself would hold that answer back
// until the wait timed out. A chat with media in flight gets a worker of its own, so a slow
// download holds back only that chat.
type inbound struct {
	ch chan func()
	mu sync.Mutex
	// stopped is set when the daemon exits. The channel is never closed, since a handler may be
	// blocked on it; put drops new events instead.
	stopped bool
	// pending counts the events put and not yet finished, so an exit can wait for them.
	pending int
	// changed gets a signal each time an event finishes and each time a chat line ends.
	changed chan struct{}
	// lines holds a line of events for each chat that has media in flight.
	lines map[string]*chatLine
}

// chatLine is the events of one chat that wait behind its media, in arrival order.
type chatLine struct {
	events []func()
}

// inboundDepth is how many events can wait for the worker before the event handler waits too.
const inboundDepth = 1024

func newInbound() *inbound {
	in := &inbound{ch: make(chan func(), inboundDepth), changed: make(chan struct{}, 1), lines: map[string]*chatLine{}}
	go in.work()
	return in
}

// work runs the queued events one by one. An exit from the worker itself runs a second one,
// so the events behind it are not lost.
func (in *inbound) work() {
	for f := range in.ch {
		in.run(f)
	}
}

func (in *inbound) run(f func()) {
	defer func() {
		in.mu.Lock()
		in.pending--
		in.mu.Unlock()
		select {
		case in.changed <- struct{}{}:
		default:
		}
	}()
	f()
}

func (in *inbound) put(f func()) {
	in.mu.Lock()
	if in.stopped {
		in.mu.Unlock()
		return
	}
	in.pending++
	in.mu.Unlock()
	in.ch <- f
}

// putMessage puts a message on the inbound worker. A message with media goes to a worker for
// its chat, so its download holds back no other chat.
func (in *inbound) putMessage(s *server, m wire.InMsg) {
	media := m.Image != nil || m.Voice != nil || m.Media != nil
	in.putChat(m.Chat, media, func() { s.onMessage(m) })
}

// putChat puts an event of one chat. Run on the inbound worker, it goes to the chat's worker
// when the chat has media in flight, or is media itself; the chat's line then keeps the events
// of that chat in arrival order, behind the download. Any other event runs right there.
func (in *inbound) putChat(chat string, media bool, f func()) {
	in.put(func() {
		in.mu.Lock()
		line := in.lines[chat]
		if line == nil && !media {
			in.mu.Unlock()
			f()
			return
		}
		// The event counts as pending until the chat worker has run it, so an exit waits.
		in.pending++
		if line != nil {
			line.events = append(line.events, f)
			in.mu.Unlock()
			return
		}
		line = &chatLine{events: []func(){f}}
		in.lines[chat] = line
		in.mu.Unlock()
		go in.chat(chat, line)
	})
}

// chat runs a chat's line one event at a time, and ends when the line is empty.
func (in *inbound) chat(chat string, line *chatLine) {
	for {
		in.mu.Lock()
		if len(line.events) == 0 {
			delete(in.lines, chat)
			in.mu.Unlock()
			// The last event already sent its signal while the line was still here, so a
			// waiter that looked then saw a chat line left. Tell it again now the line is gone.
			select {
			case in.changed <- struct{}{}:
			default:
			}
			return
		}
		f := line.events[0]
		line.events = line.events[1:]
		in.mu.Unlock()
		in.run(f)
	}
}

// finish stops new events and waits until the ones already put are done, or until deadline.
// The caller may be the worker itself, running one event: then that event is not waited for,
// and a second worker runs the events behind it.
func (in *inbound) finish(deadline time.Time, fromWorker bool) {
	in.mu.Lock()
	in.stopped = true
	in.mu.Unlock()
	self := 0
	if fromWorker {
		self = 1
		go in.work()
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	for {
		in.mu.Lock()
		left := in.pending - self
		in.mu.Unlock()
		if left <= 0 {
			return
		}
		select {
		case <-in.changed:
		case <-timer.C:
			return
		}
	}
}

// eventHandler handles whatsmeow's events. whatsmeow runs it for one event at a time, so it
// never waits for s.mu: anything that needs the lock goes to the in worker, in arrival order.
func eventHandler(s *server, cli *whatsmeow.Client, in *inbound, rec *recoveries, qr, paired chan struct{}) func(interface{}) {
	// One handler serves one daemon run, so a reconnect finds the links this run already asked.
	linkTries := &dispatcherLinkTries{}
	refused := &linkRefusal{}
	return func(e interface{}) {
		s.activityProbe.Observe(e)
		switch v := e.(type) {
		case *events.QR:
			select {
			case qr <- struct{}{}:
			default:
			}
		case *events.PairSuccess:
			select {
			case paired <- struct{}{}:
			default:
			}
			user := v.ID.User
			in.put(func() { s.onPaired(user) })
		case *events.LoggedOut:
			// Behind the queued messages, so the ones WhatsApp already counts as delivered
			// reach the inbox before the daemon exits. A media download on a chat worker
			// only gets the exit budget, so a slow one can still be cut off.
			in.put(s.onLoggedOut)
		case *events.StreamReplaced, *events.TemporaryBan, *events.ClientOutdated:
			// WhatsApp refused the link and the library will not connect again. Like a logout,
			// the stop waits behind the queued messages, then turns the daemon off with the reason.
			in.put(refused.stopFor(s, e))
		case *events.Connected:
			// Reading the joined groups is a server call, so it must not hold up the handler.
			go wsops.AfterConnect(s.wa, s.dir)
			// A link ask is a server call too, and it needs WhatsApp up.
			go s.fillDispatcherLinks(linkTries)
			s.clearLostSideQuestions()
		case *events.JoinedGroup:
			j := phoneGroupOf(v)
			in.put(func() { s.onJoinedGroup(j) })
		case *events.GroupInfo:
			// A deleted group, or one this account left, is gone, so its records go too. The
			// joined list is read again, since only a trusted list may drop anything.
			if user, lid := s.wa.Self(); chatgroups.GroupLeftOrDeleted(v, user, lid) {
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
					defer cancel()
					wsops.DropGoneGroups(ctx, s.wa, s.dir)
				}()
			}
			if v.Topic != nil && !v.Topic.TopicDeleted {
				group, topic := v.JID.ToNonAD().String(), v.Topic.Topic
				var senders []string
				for _, sender := range []*types.JID{v.Sender, v.SenderPN} {
					if sender != nil && !sender.IsEmpty() {
						senders = append(senders, sender.ToNonAD().String())
					}
				}
				in.put(func() { s.onGroupTopic(group, topic, senders) })
			}
		case *events.Archive:
			s.onArchiveChange(v.JID.ToNonAD().String(), v.Action.GetArchived(), v.FromFullSync)
		case *events.AppStateSyncComplete:
			if v.Recovery {
				rec.done(v.Name)
			}
		case *events.Message:
			chat := v.Info.Chat.ToNonAD().String()
			user, lid := s.wa.Self()
			other := chatgroups.FromOther(v.Info.MessageSource, user, lid)
			// An Announcement reaction arrives encrypted. Decoding it is the only way to learn
			// what it answers, so an undecodable one is dropped rather than guessed at.
			if v.Message.GetEncReactionMessage() != nil {
				in.putChat(chat, false, func() {
					if m, ok := chatgroups.EncryptedReaction(context.Background(), s.wa, s.dir, cli, v); ok {
						s.onReaction(m)
					}
				})
				return
			}
			if r := v.Message.GetReactionMessage(); r != nil {
				m := wire.InMsg{Chat: chat, ID: v.Info.ID, Time: v.Info.Timestamp.Unix(), Text: r.GetText(), Target: r.GetKey().GetID(), Other: other}
				in.putChat(chat, false, func() { s.onReaction(m) })
				return
			}
			// An edit or a delete is not a new order. It goes on as its own kind of item, or is
			// dropped when it names nothing to change.
			if kind, target, text, ok := orderChange(v.Message); ok {
				if kind != "" {
					c := wire.InMsg{Kind: kind, Chat: chat, ID: v.Info.ID, Time: v.Info.Timestamp.Unix(), Text: text, Target: target, Other: other}
					in.putChat(chat, false, func() { s.onOrderChange(c) })
				}
				return
			}
			m := wire.InMsg{Chat: chat, ID: v.Info.ID, Time: v.Info.Timestamp.Unix(), Text: messageText(v.Message), Quoted: quotedID(v.Message), Other: other}
			for _, ci := range []*waE2E.ContextInfo{v.Message.GetExtendedTextMessage().GetContextInfo(), v.Message.GetImageMessage().GetContextInfo(), v.Message.GetAudioMessage().GetContextInfo(), v.Message.GetVideoMessage().GetContextInfo(), v.Message.GetDocumentMessage().GetContextInfo()} {
				m.Forwarded = m.Forwarded || ci.GetIsForwarded() || ci.GetForwardingScore() > 0
			}
			if img := v.Message.GetImageMessage(); img != nil {
				m.Text = img.GetCaption()
				m.Image = func(ctx context.Context) ([]byte, error) { return cli.Download(ctx, img) }
			}
			if au := v.Message.GetAudioMessage(); au != nil {
				m.Voice = func(ctx context.Context) ([]byte, error) { return cli.Download(ctx, au) }
			}
			if video := v.Message.GetVideoMessage(); video != nil {
				m.Text = video.GetCaption()
				m.Attachment = &wire.Attachment{Kind: "video", MIME: video.GetMimetype()}
				m.MediaSize = video.GetFileLength()
				m.Media = func(ctx context.Context) ([]byte, error) { return cli.Download(ctx, video) }
			}
			if doc := v.Message.GetDocumentMessage(); doc != nil {
				m.Text = doc.GetCaption()
				m.Attachment = &wire.Attachment{Kind: "document", Name: doc.GetFileName(), MIME: doc.GetMimetype()}
				m.MediaSize = doc.GetFileLength()
				m.Media = func(ctx context.Context) ([]byte, error) { return cli.Download(ctx, doc) }
			}
			in.putMessage(s, m)
		}
	}
}

// recoveryKey holds, in a request's context, the collections that request already tried to recover.
type recoveryKey struct{}

// withRecoveryBudget gives a request its own budget: each collection is recovered at most once,
// so a request that sends many changes to a broken collection waits for the phone only once.
func withRecoveryBudget(ctx context.Context) context.Context {
	return context.WithValue(ctx, recoveryKey{}, map[appstate.WAPatchName]error{})
}

// needsRecovery says whether a send failed because the local app state no longer matches the
// server's: whatsmeow cannot verify the server's patches, or the server answers 409 conflict.
// Other errors (a 500, a closed connection) are not fixed by a recovery.
func needsRecovery(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, appstate.ErrMismatchingLTHash) ||
		(errors.Is(err, whatsmeow.ErrAppStateUpdate) && strings.Contains(err.Error(), `code="409"`))
}

// sendWithRecovery sends one app state change. When the collection is broken it repairs it
// once and sends once more. A collection whose local version is 0 is filled from the server
// copy (fill); any other version, or one that cannot be read, asks the phone (recoverFn). A
// repair that fails is logged, and later sends for that collection in the same request fail at
// once with the first error. It never asks whatsmeow for a full sync: whatsmeow deletes the
// local copy first, and a failed fetch leaves the collection empty, so every later write fails
// (BUG-0108).
//
// Every write leaves one log line with the local version it was based on and how it ended, so
// the next broken collection can be tied to the write that broke it. A version that cannot be
// read only changes the line; the write still goes.
func sendWithRecovery(ctx context.Context, name appstate.WAPatchName, send func() error, recoverFn func(context.Context, appstate.WAPatchName) error, version func(context.Context, appstate.WAPatchName) (uint64, error), fill func(context.Context, appstate.WAPatchName) error) error {
	base := "base unknown"
	if v, verr := version(ctx, name); verr == nil {
		base = fmt.Sprintf("base v%d", v)
	}
	outcome, err := sendAndRecover(ctx, name, send, recoverFn, version, fill)
	fmt.Fprintf(os.Stderr, "walkie: app state write %s %s: %s\n", name, base, outcome)
	return err
}

// sendAndRecover does the work of sendWithRecovery and says in words how the write ended.
func sendAndRecover(ctx context.Context, name appstate.WAPatchName, send func() error, recoverFn func(context.Context, appstate.WAPatchName) error, version func(context.Context, appstate.WAPatchName) (uint64, error), fill func(context.Context, appstate.WAPatchName) error) (string, error) {
	budget, _ := ctx.Value(recoveryKey{}).(map[appstate.WAPatchName]error)
	if failed := budget[name]; failed != nil {
		return "skipped, the collection failed earlier in this request", failed
	}
	err := send()
	if !needsRecovery(err) {
		return writeOutcome(err), err
	}
	if _, tried := budget[name]; tried {
		return writeOutcome(err), err
	}
	// The version is read after the failed send: whatsmeow may have moved it while it handled
	// the refusal.
	if v, verr := version(ctx, name); verr == nil && v == 0 {
		ferr := fill(ctx, name)
		if ferr == nil {
			if budget != nil {
				budget[name] = nil
			}
			err = send()
			return writeOutcome(err) + " after a fill from the server", err
		}
		if !errors.Is(ferr, whatsapp.ErrFillTriedBefore) {
			if budget != nil {
				budget[name] = err
			}
			return "no fill, " + whatsapp.FillClass(ferr), err
		}
	}
	if rerr := recoverFn(ctx, name); rerr != nil {
		if budget != nil {
			budget[name] = err
		}
		var waits recoveryWaits
		if errors.As(rerr, &waits) {
			return "no recovery answer, next ask after " + waits.until.Local().Format("15:04"), err
		}
		return "no recovery answer", err
	}
	if budget != nil {
		budget[name] = nil
	}
	err = send()
	return writeOutcome(err) + " after a phone recovery", err
}

// maxOutcomeError keeps one odd error from filling the log.
const maxOutcomeError = 120

// writeOutcome names how one send of an app state write ended.
func writeOutcome(err error) string {
	switch {
	case err == nil:
		return "ok"
	// A 409 is checked first: when the patches fetched after it fail too, the server's no
	// came first.
	case errors.Is(err, whatsmeow.ErrAppStateUpdate) && strings.Contains(err.Error(), `code="409"`):
		return "conflict"
	case errors.Is(err, appstate.ErrMismatchingLTHash):
		return "mismatching hash"
	}
	text, _, _ := strings.Cut(err.Error(), "\n")
	// A chat id must never reach the log. It looks like 12345@g.us, so the cut starts at the
	// beginning of the word that holds the first @, which drops the number in front of it too.
	if at := strings.Index(text, "@"); at >= 0 {
		text = text[:strings.LastIndexAny(text[:at], " \t")+1]
	}
	if r := []rune(text); len(r) > maxOutcomeError {
		text = string(r[:maxOutcomeError])
	}
	return strings.TrimSpace("error: " + text)
}

func (w realWA) InviteLink(ctx context.Context, jid string) (string, error) {
	j, err := types.ParseJID(jid)
	if err != nil {
		return "", err
	}
	return w.cli.GetGroupInviteLink(ctx, j, false)
}

func (w realWA) Rename(ctx context.Context, jid, name string) error {
	j, err := types.ParseJID(jid)
	if err != nil {
		return err
	}
	return w.cli.SetGroupName(ctx, j, name)
}

// SetGroupPhoto sets one group's icon. WhatsApp wants a JPEG and refuses other formats.
func (w realWA) SetGroupPhoto(ctx context.Context, jid string, icon []byte) (string, error) {
	j, err := types.ParseJID(jid)
	if err != nil {
		return "", err
	}
	return w.cli.SetGroupPhoto(ctx, j, icon)
}

// RemoveGroupPhoto takes the icon away. whatsmeow removes it when it gets no picture.
func (w realWA) RemoveGroupPhoto(ctx context.Context, jid string) error {
	_, err := w.SetGroupPhoto(ctx, jid, nil)
	return err
}

// Archive moves the chat to Archived.
func (w realWA) Archive(ctx context.Context, jid string) error {
	j, err := types.ParseJID(jid)
	if err != nil {
		return err
	}
	// This exact form is the one a real phone accepted in the spike of 2026-11-25.
	patch := appstate.BuildArchive(j, true, time.Time{}, nil)
	return sendWithRecovery(ctx, patch.Type, func() error { return w.cli.SendAppState(ctx, patch) }, w.askForWrite, w.localVersion, w.fill)
}

// Unarchive brings the chat back from Archived. It is the same patch with the mark off, the
// form a real phone accepted in the probe of 2026-11-25.
func (w realWA) Unarchive(ctx context.Context, jid string) error {
	j, err := types.ParseJID(jid)
	if err != nil {
		return err
	}
	patch := appstate.BuildArchive(j, false, time.Time{}, nil)
	return sendWithRecovery(ctx, patch.Type, func() error { return w.cli.SendAppState(ctx, patch) }, w.askForWrite, w.localVersion, w.fill)
}

// MarkUnread puts the unread mark on a chat, so the phone shows the agent's message as new.
// The message comes from the user's own account, so WhatsApp would show it as read.
// With a message id the mark names that message, sent from this account, so the phone knows
// which message it is for.
func (w realWA) MarkUnread(ctx context.Context, jid, msgID string) error {
	patch, err := markPatch(jid, msgID)
	if err != nil {
		return err
	}
	return sendWithRecovery(ctx, patch.Type, func() error { return w.cli.SendAppState(ctx, patch) }, w.askForWrite, w.localVersion, w.fill)
}

// markPatch builds the unread mark, naming msgID as the last message when there is one.
func markPatch(jid, msgID string) (appstate.PatchInfo, error) {
	j, err := types.ParseJID(jid)
	if err != nil {
		return appstate.PatchInfo{}, err
	}
	var key *waCommon.MessageKey
	if msgID != "" {
		key = &waCommon.MessageKey{RemoteJID: proto.String(j.String()), FromMe: proto.Bool(true), ID: proto.String(msgID)}
	}
	return appstate.BuildMarkChatAsRead(j, false, time.Now(), key), nil
}

// JoinedGroups lists the groups this account is in, by id, with their names. A person
// resolving an uncertain create is shown only what WhatsApp really has.
func (w realWA) JoinedGroups(ctx context.Context) (map[string]string, error) {
	groups, err := w.cli.GetJoinedGroups(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(groups))
	for _, g := range groups {
		out[g.JID.String()] = g.Name
	}
	return out, nil
}

func (w realWA) ForgetSession() error { return w.cli.Store.Delete(context.Background()) }

// phoneGroupOf keeps what the daemon needs from the event, so the rest never sees whatsmeow.
func phoneGroupOf(v *events.JoinedGroup) chatgroups.PhoneGroup {
	j := chatgroups.PhoneGroup{ID: v.JID.ToNonAD().String(), Type: v.Type, Topic: v.Topic, Default: v.IsDefaultSubGroup}
	if !v.LinkedParentJID.IsEmpty() {
		j.Parent = v.LinkedParentJID.ToNonAD().String()
	}
	for _, sender := range []*types.JID{v.Sender, v.SenderPN} {
		if sender != nil && !sender.IsEmpty() {
			j.Senders = append(j.Senders, sender.ToNonAD().String())
		}
	}
	return j
}

func messageText(m *waE2E.Message) string {
	if t := m.GetConversation(); t != "" {
		return t
	}
	return m.GetExtendedTextMessage().GetText()
}

// orderChange reads an edit or a delete for everyone out of a protocol message. ok is false for
// any other message. kind is "edit" or "delete", target is the id of the message it changes,
// and text is the new text of an edit. kind is empty when there is nothing to change: no
// original id, or an edit whose new content is a reaction.
func orderChange(m *waE2E.Message) (kind, target, text string, ok bool) {
	p := m.GetProtocolMessage()
	// REVOKE is the zero value of the type, so a message with no protocol part must stop here.
	if p == nil {
		return "", "", "", false
	}
	switch p.GetType() {
	case waE2E.ProtocolMessage_MESSAGE_EDIT:
		kind = "edit"
		text = changedText(p.GetEditedMessage())
		if p.GetEditedMessage().GetReactionMessage() != nil {
			kind = ""
		}
	case waE2E.ProtocolMessage_REVOKE:
		kind = "delete"
	default:
		return "", "", "", false
	}
	target = p.GetKey().GetID()
	if target == "" {
		kind = ""
	}
	return kind, target, text, true
}

// changedText is the text of an edited message: its words, or the caption of its media.
func changedText(m *waE2E.Message) string {
	if t := messageText(m); t != "" {
		return t
	}
	for _, caption := range []string{m.GetImageMessage().GetCaption(), m.GetVideoMessage().GetCaption(), m.GetDocumentMessage().GetCaption()} {
		if caption != "" {
			return caption
		}
	}
	return ""
}

// quotedID is the stanza id of the message a reply quotes, whatever kind of message the reply is.
func quotedID(m *waE2E.Message) string {
	for _, ci := range []*waE2E.ContextInfo{
		m.GetExtendedTextMessage().GetContextInfo(),
		m.GetImageMessage().GetContextInfo(),
		m.GetAudioMessage().GetContextInfo(),
		m.GetVideoMessage().GetContextInfo(),
		m.GetDocumentMessage().GetContextInfo(),
	} {
		if q := ci.GetStanzaID(); q != "" {
			return q
		}
	}
	return ""
}

// storeDSN is how the daemon opens its WhatsApp store. An incoming message and a reaction can
// write to it at the same moment. Without a wait, SQLite fails the second write at once and
// the reaction is lost. busy_timeout makes a write wait up to 5 seconds for the lock, and
// _txlock=immediate takes the write lock when a transaction begins, so one that reads first
// waits too instead of failing.
func storeDSN(dbPath string) string {
	return "file:" + dbPath + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
}

// newDaemonClient builds the one WhatsApp client the daemon uses, with all its settings, but
// does not connect it.
func newDaemonClient(dev *store.Device) *whatsmeow.Client {
	cli := whatsmeow.NewClient(dev, whatsapp.NewLog(os.Stderr, "Client"))
	cli.SetMediaHTTPClient(&http.Client{Transport: queue.BoundedMediaTransport{Base: http.DefaultTransport}})
	// Sometimes the server holds a message back and sends only an empty placeholder. whatsmeow
	// asks the phone for the real message only when this is on. Without it, a user's order
	// would be lost.
	cli.AutomaticMessageRerequestFromPhone = true
	return cli
}

func ServeMain(dir, phone string) error {
	ctx := context.Background()
	phone = delivery.DigitsOnly(phone)
	// A socket path the system cannot bind fails here, before the pairing code is asked for.
	if err := platform.SocketPathError(runtime.GOOS, dir); err != nil {
		return err
	}
	// Every file made from here on (the session db and its journal, the socket, the inbox)
	// is readable by this user only.
	platform.SyscallUmask(0o077)
	// The umask does not reach a daemon.log launchd already made, so fix its mode by hand.
	if err := whatsapp.PrivateDaemonLog(dir); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: cannot make daemon.log private:", err)
	}
	// The old launchd plist starts the daemon here without the CLI, so a restore that a
	// crash cut short is finished here too, before the lock below makes the folder.
	note, err := upkeep.FinishCutRestore(dir)
	if err != nil {
		return err
	}
	if note != "" {
		fmt.Fprintln(os.Stderr, note)
	}
	// One daemon per state folder: a second one would open a second WhatsApp connection over
	// the same store. The lock is separate from the lifecycle lock a starting CLI holds.
	release, err := platform.DaemonLock(dir)
	if err != nil {
		return err
	}
	defer release()
	dbPath := filepath.Join(dir, "meow.db")
	container, err := sqlstore.New(ctx, "sqlite", storeDSN(dbPath), whatsapp.NewLog(os.Stderr, "Database"))
	if err != nil {
		return err
	}
	dev, err := container.GetFirstDevice(ctx)
	if err != nil {
		return err
	}
	cli := newDaemonClient(dev)
	rec := newRecoveries()
	perHour, perMinute, perGroupHour := limits(dir)
	s := newServer(dir, phone, realWA{cli: cli, rec: rec, fills: whatsapp.NewFillMarks()}, delivery.NewLimiter(perHour, perMinute, perGroupHour))
	s.activityProbe, err = openGroupActivityProbe(s, os.Getenv("WALKIE_ACTIVITY_PROBE"), func(text string) {
		fmt.Fprintln(os.Stderr, text)
	})
	if err != nil {
		return err
	}
	defer s.activityProbe.Close()
	s.backfillLeft()
	// Before any message comes in, so a new /btw is never taken for one the last daemon lost.
	s.tellLostSideQuestions()
	// Old received files and inbox lines go now. A failed prune is only reported: it must
	// never stop the daemon.
	if err := upkeep.PruneReceived(dir, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: prune received:", err)
	}
	// Confirmed delivery records move to done/ and old ones there go. Same rule: a failed
	// tidy is only reported.
	if err := delivery.Tidy(dir, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: tidy deliveries:", err)
	}
	// Sends that waited for a slot go out from here, also the ones a restart left behind.
	go s.runOutbox()
	go s.runFeedback()
	go s.runTelemetry()
	go s.runQuietAlarm()
	// A group hears when its agent's context gets full, before Claude Code compacts on its own.
	go s.runContextNotices()
	// A group whose launched agent never joins is told why, without waiting for the user.
	go s.runUnboundSweep()
	// Each community icon shows whether anyone listens in its workspace.
	go s.runCommunityIcons()
	pruneTick := time.NewTicker(upkeep.PruneEvery)
	defer pruneTick.Stop()
	go s.runPrune(pruneTick.C)
	// A pairing code or a link problem reaches the phone through the app itself: one line in
	// state/meow-notify.log, and a push when the user chose one.
	s.notify = func(text string) { outbound.NotifyText(dir, text) }
	// Sleep prevention follows the watched sessions when the user turned it on: one inhibitor
	// while at least one session is watched, released after the last one and when this
	// daemon ends. A failure is only reported: messaging never waits for power management.
	state := newCLI(dir)
	// A previous daemon may have died without releasing its inhibitor: end that one before
	// anything else, even when sleep prevention is off now.
	upkeep.ReapStaleInhibitor(dir)
	// The same goes for a lid hold: a record left behind means that daemon died holding it.
	if err := platform.ReleaseStaleLid(dir); err != nil {
		fmt.Fprintln(os.Stderr, "walkie:", err)
	}
	inhibitor := newSleepInhibitor(state)
	lid := platform.NewLidHolder()
	go func() {
		tick := time.NewTicker(upkeep.LeaseTick)
		defer tick.Stop()
		for {
			inhibitor.reconcileDir(dir, upkeep.SleepPreference(&state.Env))
			// The pslog child follows the lid switch alone, so a power change is known the moment
			// a session starts being watched.
			lid.FollowPower(upkeep.LidPreference(&state.Env))
			lid.Reconcile(dir, upkeep.SleepPreference(&state.Env) && upkeep.LidPreference(&state.Env) && len(watching.WatchedSessions(&state.Env)) > 0)
			<-tick.C
		}
	}()
	// A failed turn is told to its group from here, since no other process stays alive to do it.
	go func() {
		tick := time.NewTicker(harnessrt.HarnessCheckEvery)
		defer tick.Stop()
		for now := range tick.C {
			s.checkHarnesses(now)
		}
	}()
	defer inhibitor.reconcileDir(dir, false)
	defer lid.Stop(dir)
	// A daemon that ends before any account was paired never saw a message or a pairing the
	// backup lacks, so it puts the migration record back and recover stays open. Paired once
	// stays paired, even after a later logout. The store's own account is checked too, so a
	// pairing that lands just as the daemon stops is never undone.
	var act atomic.Pointer[upkeep.Activation]
	var everPaired atomic.Bool
	releaseActivation := func() {
		if err := act.Load().Release(everPaired.Load() || cli.Store.ID != nil); err != nil {
			fmt.Fprintln(os.Stderr, "walkie:", err)
		}
	}
	qr := make(chan struct{}, 1)
	paired := make(chan struct{}, 1)
	in := newInbound()
	// Every way the daemon ends goes through one exit, so none leaves the inhibitor or the lid
	// hold behind: no process may keep a machine awake after the session that asked for it is
	// gone. It also finishes the messages and pushes still in flight.
	exit := &daemonExit{
		budget:      exitBudget,
		closeIntake: s.closeIntake,
		in:          in,
		posts:       &s.posts,
		cleanup: []func(){
			// WhatsApp must still be connected for the gray uploads, so they go first.
			s.grayCommunitiesOnQuit,
			s.activityProbe.Close,
			func() { inhibitor.reconcileDir(dir, false) },
			func() { lid.Stop(dir) },
			releaseActivation,
		},
		exit: os.Exit,
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	wireExits(s, exit, signals)
	cli.AddEventHandler(eventHandler(s, cli, in, rec, qr, paired))
	// The activation boundary: from here on the new application may touch WhatsApp, so a
	// rollback must keep the live state instead of restoring the backup over it.
	if _, err := upkeep.ConnectActivated(dir, cli.Connect, act.Store); err != nil {
		return exit.afterServe(err)
	}
	everPaired.Store(cli.Store.ID != nil)
	defer releaseActivation()
	if cli.Store.ID == nil {
		// whatsmeow wants the login socket up (first QR event) before a pairing code.
		select {
		case <-qr:
		case <-time.After(30 * time.Second):
			return exit.afterServe(fmt.Errorf("no login socket from WhatsApp"))
		}
		code, err := cli.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (macOS)")
		if err != nil {
			return exit.afterServe(err)
		}
		fmt.Println("pairing code:", code)
		s.notify("link WhatsApp, kode: " + code)
		exit.watchPairing(paired, time.After(150*time.Second), func() { everPaired.Store(true) }, func() {
			s.notify("kode WhatsApp kedaluwarsa, kode baru menyusul")
		})
	} else if user := cli.Store.ID.User; delivery.DigitsOnly(user) != phone {
		// The wrong-account exit runs on the inbound worker, the way its event does.
		done := make(chan struct{})
		in.put(func() {
			defer close(done)
			s.onPaired(user)
		})
		<-done
	}
	// A park that could not finish its saves left its group named where routes read. It goes
	// before the socket opens, so no request finds it there.
	s.dropParkedLeftovers()
	ln, err := platform.ListenSocket(filepath.Join(dir, "meow.sock"))
	if err != nil {
		return exit.afterServe(err)
	}
	go func() {
		if err := s.codexExit.recover(); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: Codex exit recovery:", err)
		}
	}()
	// A start that died while this daemon was down left its claimed group with no session.
	// It waits for WhatsApp, so it runs beside the socket instead of before it.
	// After that, every free group whose archive failed at its park is archived again, so
	// it does not stay in the chat list for good. A give-back above may add to them.
	go func() {
		s.returnStaleClaims(ctx)
		// The pass holds parkMu and appMu, and an archive can start a fill that fetches from
		// the server. Without a time limit a slow server would hold both locks for good.
		archiveCtx, cancel := context.WithTimeout(ctx, daemonapi.RequestTimeout)
		defer cancel()
		s.archiveOwedParked(archiveCtx)
	}()
	return exit.afterServe(s.serve(ln))
}

// limits reads "per_hour=N", "per_minute=N" and "per_group_hour=N" from state/config.
// The defaults are 120, 20 and 30. A line that is not a number leaves its default alone.
func limits(dir string) (int, int, int) {
	hour, minute, group := 120, 20, 30
	data, _ := os.ReadFile(filepath.Join(dir, "config"))
	for _, line := range splitLines(string(data)) {
		fmt.Sscanf(line, "per_hour=%d", &hour)
		fmt.Sscanf(line, "per_minute=%d", &minute)
		fmt.Sscanf(line, "per_group_hour=%d", &group)
	}
	return hour, minute, group
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i, c := range s {
		if c == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
