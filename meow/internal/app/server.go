package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/lifecycle"
	"walkie/internal/orderbook"
	"walkie/internal/outbound"
	"walkie/internal/parking"
	"walkie/internal/peers"
	"walkie/internal/permission"
	"walkie/internal/phonestart"
	"walkie/internal/platform"
	"walkie/internal/push"
	"walkie/internal/queue"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
	"walkie/internal/wsops"
)

type server struct {
	codexExit     *codexExitCoordinator
	activityProbe *chatgroups.GroupActivityProbe
	mu            sync.Mutex
	// orders keeps the open orders and the reaction queue that shows their progress.
	orders orderbook.OrderBook
	// appMu lets one app state change (an unread mark, a chat delete, a recovery) talk to
	// WhatsApp at a time: whatsmeow does not order them, and two at once can clash over the
	// version. It is a channel so a wait can stop when time runs out. Never taken under mu.
	appMu chan struct{}
	dir   string // the skill's state folder
	phone string // the number given to /walkie setup; the only account this daemon may serve
	wa    whatsapp.Service
	limit *delivery.Limiter
	// out holds the sends that wait for a slot, on disk so a restart keeps them.
	out *delivery.Outbox
	// warned holds when each group last heard the send limit is almost used. s.mu guards it.
	warned map[string]time.Time
	// clearing holds the groups a /new clears right now, so the outbox holds their sends
	// until the backlog is set aside. s.mu guards it.
	clearing map[string]bool
	// holdSends holds the Announcements a /new clears right now. Every send to one of them
	// waits in the outbox until the clear ends, so the clear never takes a message another
	// session just sent there. s.mu guards it.
	holdSends map[string]bool
	// parkMu lets one park run at a time, so two parks never pick the same free number. It is
	// taken with s.mu let go, and s.mu may be taken under it, never the other way.
	parkMu sync.Mutex
	// parkDressing holds the groups a park or a give back is turning into a parked group right
	// now. They are not in the parked list yet, but they may get the parked note. parkMu
	// guards it.
	parkDressing map[string]bool
	// heldExits holds, per session, the exit or close word that open orders held, and when it
	// came, so the same word again soon ends the session anyway. s.mu guards it.
	heldExits map[int]lifecycle.HeldExit
	// exits holds the sessions whose exit or close is still running. It has its own lock.
	exits lifecycle.Runs
	// notKeptAt is when each group last heard "Not queued, send it again." for an unreadable
	// groups file. The notice comes back as an echo, which must not start another one.
	notKeptAt map[string]time.Time
	// sendCtx gives one queued send its deadline. A field, so a test can end the deadline at the
	// moment the send starts and not before. nil gives outboxSendTimeout from now.
	sendCtx func() (context.Context, context.CancelFunc)
	// outboxWake tells the outbox loop a send was queued.
	outboxWake   chan struct{}
	feedbackWake chan struct{}
	feedbackHTTP *report.FeedbackClient
	// telemetry holds this machine's daily counts; the daemon only sends them.
	telemetry     *report.TelemetryStore
	telemetryHTTP *report.FeedbackClient
	wrong         bool // linked to some other account: everything stops
	link          linkWatch
	// unsavedEnd holds the chat and id of each scheduled message that is done, but whose end could
	// not be saved. The files say it still waits, so without this it would go out again.
	unsavedEnd sync.Map
	notify     func(text string)
	// adoptLaunch starts the agent of a phone group. A field, so a test never starts one.
	adoptLaunch func(p chatgroups.PendingGroup, c phonestart.GroupChoice)
	// background runs slow WhatsApp work off the one inbound worker. A field, so a test can wait.
	background func(f func())
	exit       func(code int) // os.Exit; launchd starts the daemon again, which asks a fresh code
	// deleteAgain is how long after the first chat delete of a left group the second one goes out.
	deleteAgain time.Duration
	q           *queue.Queues
	perms       *permission.PermWaits
	// afterAck runs after any ack answer is written, for a wait or a peek, failed or OK. Only
	// tests set it, to hold the connection there, and they set it before serve starts; it is
	// nil in the daemon.
	afterAck func()
	// beforeRelease runs just before a connection's replies go back to the queue. Only tests
	// set it, before the connection opens, to slow the give-back down; it is nil in the daemon.
	beforeRelease func()
	// keepalive is how often an open wait gets a keepalive line; 0 means queue.KeepaliveEvery.
	keepalive time.Duration
	// quit is closed when a quit request asks the daemon to stop; quitOnce keeps it to one close.
	quit     chan struct{}
	quitOnce sync.Once
	// offAsked says the stop came from a quit request (`walkie daemon off`), not a restart, so
	// the exit grays the community icons.
	offAsked atomic.Bool
	// listener is the socket serve answers on, so an exit can close it from anywhere.
	listener atomic.Pointer[net.Listener]
	// wake brings a paused session back after a resume message. A test replaces it.
	wake func(n int)
	// wakeCmd builds the resume child a wake runs; wakes counts the wakes still running.
	wakeCmd func(name string, args ...string) *exec.Cmd
	wakes   sync.WaitGroup
	// names holds the one group name still waiting to be typed into each session's harness.
	// It has its own lock.
	names harnessrt.Naming
	// dresses marks the sessions whose attach dress is running, so a second attach waits its turn.
	// It has its own lock.
	dresses lifecycle.Runs
	// posts counts the mark-and-push workers that still run after an answer. A test waits on it.
	posts sync.WaitGroup
	// wakings holds the sessions with a wake or a delivered resume running. It has its own lock.
	wakings lifecycle.Runs
	// takeovers holds the sessions a /takeover is moving now.
	takeovers lifecycle.Takeovers
	// newWaits holds the sessions that wait for the conversation a /new asked for. It has its
	// own lock.
	newWaits lifecycle.Runs
	// side holds what /btw needs. It has its own locks.
	side sideQuestions
	// shell holds what ! needs. It has its own lock.
	shell shellCommands
	// unwatchedTimer runs f once d has passed. A test replaces it, so no test waits two minutes.
	unwatchedTimer func(d time.Duration, f func())
	// sayStarted tells a group which agent started in it, in the background. A field, since most
	// tests start sessions and count only the messages they are about.
	sayStarted func(n int, asked string)
	// effortPauses starts one wait for an effort: the func it gives pauses before the next look,
	// or says no when no look is left. A test replaces it, so none waits for real.
	effortPauses func() func() bool
}

func newServer(dir, phone string, wa whatsapp.Service, limit *delivery.Limiter) *server {
	s := &server{appMu: make(chan struct{}, 1), dir: dir, phone: delivery.DigitsOnly(phone), wa: wa, limit: limit, out: delivery.NewOutbox(dir), outboxWake: make(chan struct{}, 1), feedbackWake: make(chan struct{}, 1), feedbackHTTP: report.NewFeedbackClient(nil), telemetry: report.NewTelemetryStore(dir), telemetryHTTP: report.NewFeedbackClient(nil), notify: func(string) {}, exit: os.Exit, deleteAgain: 2 * time.Second, q: queue.NewQueues(), perms: permission.NewPermWaits(), quit: make(chan struct{})}
	// The reaction caps follow the hourly send limit, read once here like the send limits.
	s.orders.PerHour = limit.PerHour
	s.wake = s.startWake
	s.wakeCmd = exec.Command
	s.adoptLaunch = s.launchPendingGroup
	s.background = func(f func()) { go f() }
	s.side.limit = sideQuestionLimit
	s.shell.run, s.shell.now, s.shell.look, s.shell.stopGrace = launcher.RunShell, time.Now, shellLook, shellStopGrace
	s.unwatchedTimer = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	s.sayStarted = s.tellStarted
	s.effortPauses = func() func() bool { return pausesWithin(s.quit, effortWait, effortPause) }
	s.codexExit = newCodexExitCoordinator(dir, s.quit)
	return s
}

// ours says whether the linked session belongs to the setup number. Nothing is written or
// sent for any other account, even when the unlink of that account has not gone through.
func (s *server) ours() bool {
	user, _ := s.wa.Self()
	u, _, ok := userOf(user)
	return !s.wrong && ok && u == s.phone
}

// linkStatus says how the link stands, with the words the status command uses: "unlinked" when
// no account is linked, "wrongaccount" for another account, and "" when the link is ours.
func (s *server) linkStatus() string {
	user, _ := s.wa.Self()
	switch {
	case user == "":
		return "unlinked"
	case !s.ours():
		return "wrongaccount"
	}
	return ""
}

// userOf is delivery.JIDUser under another name: inside handle and ours, a local variable is named user.
func userOf(jid string) (string, string, bool) { return delivery.JIDUser(jid) }

// sendBudget is the least time a send needs before WhatsApp is called. A send that waited
// long for the lock could reach WhatsApp just before its deadline, run out while waiting
// for the ack, and leave no way to tell whether the message went out.
// A var, so a test can change it.
var sendBudget = 15 * time.Second

// backfillLeft adds to state/left-groups every group the inbox holds that is no longer live.
// The inbox only ever keeps chats walkie may read (its own groups, and the self chat in an old inbox), so
// each group in it is one it made. Groups left before left-groups existed are found this way.
// It runs at every start; a line it cannot read is skipped, and no error stops the daemon.
func (s *server) backfillLeft() {
	// parkMu keeps a park or a take from moving a group while the lists are read. It comes
	// before s.mu.
	s.parkMu.Lock()
	defer s.parkMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(filepath.Join(s.dir, "inbox.jsonl"))
	if err != nil {
		if !os.IsNotExist(err) {
			fmt.Fprintln(os.Stderr, "walkie: backfill:", err)
		}
		return
	}
	defer f.Close()
	set, community, err := clienv.GroupsIn(s.dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: backfill:", err)
		return
	}
	left, err := clienv.LeftGroups(s.dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: backfill:", err)
		return
	}
	// A parked or claimed group is not in state/groups, but walkie still owns it. Marked left,
	// its next close would leave it instead of parking it. When a list cannot be read, no group
	// can be told apart, so nothing new is marked at this start.
	owned, err := parking.ParkedOrClaimed(s.dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: backfill:", err)
		return
	}
	added := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var m struct{ Chat string }
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if strings.HasSuffix(m.Chat, "@g.us") && !set[m.Chat] && !owned[m.Chat] && m.Chat != community && !left[m.Chat] {
			left[m.Chat] = true
			added = true
		}
	}
	// A read error ends the scan early; what was found so far is still kept below.
	if err := sc.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: backfill: inbox.jsonl:", err)
	}
	if added {
		if err := clienv.SaveLeftGroups(s.dir, left); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: backfill:", err)
		}
	}
}

func (s *server) handle(r wire.Request) daemonapi.Response {
	// A file that has to wait is queued before any upload.
	r, resp, queued := s.queueFileIfWaiting(r)
	if queued {
		return resp
	}
	// The file is uploaded first, so the request's own time starts after it.
	r, resp, ok := s.upload(r)
	if !ok {
		return resp
	}
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
	defer cancel()
	return s.handleCtx(ctx, r)
}

func (s *server) handleCtx(ctx context.Context, r wire.Request) daemonapi.Response {
	// One request asks the phone to recover a broken app state collection at most once.
	ctx = withRecoveryBudget(ctx)
	// A file that has to wait is queued before the upload: an upload made now would be stale by
	// its turn.
	r, resp, queued := s.queueFileIfWaiting(r)
	if queued {
		return resp
	}
	r, resp, ok := s.upload(r)
	if !ok {
		return resp
	}
	resp = s.handleLocked(ctx, r)
	// The only place a request goes on after s.mu is let go.
	if resp.After != nil {
		return resp.After()
	}
	return resp
}

// upload does the slow part of a file send before s.mu is taken: the checks, the read, the
// decode and the upload. A slow file then holds up no other request. Any other request, and a
// file already uploaded, comes back as it is. When ok is false, resp is the answer.
func (s *server) upload(r wire.Request) (out wire.Request, resp daemonapi.Response, ok bool) {
	if (r.Cmd != "senddoc" && r.Cmd != "sendimage") || r.Media != nil {
		return r, daemonapi.Response{}, true
	}
	// A file queueFileIfWaiting already read is not read again.
	f := r.Read
	if f == nil {
		m, data, kind, resp, ok := readFileSend(r)
		if !ok {
			return r, resp, false
		}
		f = &wire.FileRead{M: m, Data: data, Kind: kind}
	}
	m := f.M
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.UploadTimeout)
	defer cancel()
	up, err := s.wa.Upload(ctx, f.Data, f.Kind)
	if err != nil {
		// A link that is down also fails the upload. Say so, as the send would, so the sender
		// learns it from this answer. The lock is taken only here, after the slow part.
		s.mu.Lock()
		s.limit.GiveBack(r)
		link := s.linkStatus()
		s.mu.Unlock()
		if link != "" {
			return r, daemonapi.RefuseLink(link), false
		}
		// No message went out, so a timeout here is still a plain NOT SENT.
		return r, daemonapi.Fail("NOT SENT: " + err.Error()), false
	}
	m.Up = up
	r.Media = m
	return r, daemonapi.Response{}, true
}

// readFileSend runs the checks of a file send and reads the file: everything but the upload.
// A refused file never takes a slot or a place in the outbox. When ok is false, resp is the
// answer.
func readFileSend(r wire.Request) (m *wire.UploadedFile, data []byte, kind whatsmeow.MediaType, resp daemonapi.Response, ok bool) {
	m = &wire.UploadedFile{Name: filepath.Base(r.File)}
	kind = whatsmeow.MediaDocument
	if r.Cmd == "sendimage" {
		// A picture is read and checked once, here, so a refused one never uses a rate limit
		// slot. The bytes read here are the ones uploaded.
		pic, err := wire.LoadPicture(r.File)
		switch {
		case errors.Is(err, wire.ErrNotPicture):
			return nil, nil, kind, daemonapi.Fail("NOT SENT: " + r.File + " is not a PNG or JPEG picture"), false
		case errors.Is(err, wire.ErrTooBig):
			return nil, nil, kind, daemonapi.Fail("NOT SENT: " + r.File + " is over 50 megapixels; send it with --doc"), false
		case err != nil:
			return nil, nil, kind, daemonapi.Fail("NOT SENT: cannot read " + r.File), false
		}
		m.Pic, data, kind = pic, pic.Data, whatsmeow.MediaImage
		return m, data, kind, daemonapi.Response{}, true
	}
	data, err := wire.LoadDoc(r.File)
	switch {
	case errors.Is(err, wire.ErrDocTooBig):
		return nil, nil, kind, daemonapi.Fail("NOT SENT: " + r.File + " is over 100 MiB"), false
	case err != nil:
		return nil, nil, kind, daemonapi.Fail("NOT SENT: cannot read " + r.File), false
	}
	return m, data, kind, daemonapi.Response{}, true
}

// queueFileIfWaiting puts a file send in the outbox when it cannot go now, before any upload.
// The bytes already read are the ones copied, so a file changed later cannot change what goes
// out. queued is false when the file may go now, or when the send is not one walkie may make;
// the normal send path then answers. A file that may go takes its slot here and carries the
// bytes it read, so a cap that fills during the upload cannot refuse it and nothing is read twice.
func (s *server) queueFileIfWaiting(r wire.Request) (out wire.Request, resp daemonapi.Response, queued bool) {
	if (r.Cmd != "senddoc" && r.Cmd != "sendimage") || r.Media != nil || r.Read != nil {
		return r, daemonapi.Response{}, false
	}
	m, data, kind, resp, ok := readFileSend(r)
	if !ok {
		return r, resp, true
	}
	r.Read = &wire.FileRead{M: m, Data: data, Kind: kind}
	s.mu.Lock()
	defer s.mu.Unlock()
	set, _, err := clienv.GroupsIn(s.dir)
	if err != nil || s.linkStatus() != "" {
		return r, daemonapi.Response{}, false
	}
	now := time.Now()
	st := delivery.ReadSessions(s.dir, now)
	to := r.To
	if parkedNow(s.dir)[to] || (!delivery.AllowedTarget(to, set) && st.Channel[to] == 0) {
		return r, daemonapi.Response{}, false
	}
	if !s.othersWait(now, to) && s.limit.Free(now, to) {
		// Taken now, under the same lock as the check, so the upload cannot lose it.
		if ok, _ := s.takeSlot(now, to); ok {
			r.SlotAt = now
		}
		return r, daemonapi.Response{}, false
	}
	itemKind := delivery.OutboxDocument
	if r.Cmd == "sendimage" {
		itemKind = delivery.OutboxImage
	}
	id := s.wa.NewID()
	req := wire.Request{Cmd: r.Cmd, To: to, Name: filepath.Base(r.File), Unread: r.Unread}
	// The caption waits with the file, so the file shows it when it goes out later.
	if caption := r.Parts["caption"]; caption != "" {
		req.Parts = map[string]string{"caption": caption}
	}
	// A file sent after its text waits behind it, and fails when that text fails.
	it, err := s.out.AddFile(delivery.OutboxItem{ID: id, Kind: itemKind, Req: req, Queued: now, After: r.Parts["after"]}, data, 1)
	if errors.Is(err, delivery.ErrQueueFull) {
		return r, daemonapi.Fail("NOT SENT: queue full"), true
	}
	if err != nil {
		return r, daemonapi.Fail("NOT SENT: cannot queue: " + brief.Line(err.Error())), true
	}
	if n := delivery.SessionOfChat(st, to); n != 0 {
		if err := delivery.RegisterSent(filepath.Join(s.dir, "sessions", strconv.Itoa(n)), id); err != nil {
			s.out.Remove(it)
			return r, daemonapi.Fail("NOT SENT: cannot register message: " + err.Error()), true
		}
	}
	s.wakeOutbox()
	return r, daemonapi.Response{OK: true, ID: id, Status: "queued", Parts: map[string]string{"eta": s.out.QueuedETA(s.limit, now, to).Format("15:04")}}, true
}

// afterSend is the work a sent message leaves for after its answer: the push the sender built
// first, then the unread mark. The mark can be slow or fail, so the push never waits for it.
// Each may fail on its own without the other or the send suffering; a failure is a log line.
// It is nil when the sender asked for neither. An empty id skips the mark.
func (s *server) afterSend(to, id string, r wire.Request) func() {
	if !r.Unread && r.Push == nil {
		return nil
	}
	unread, pushReq := r.Unread && id != "", r.Push
	return func() {
		if pushReq != nil {
			server, token := outbound.PushTarget(s.dir, pushReq)
			if err := push.NtfyTo(server, token, s.dir, pushReq.Title, pushReq.Note, pushReq.Click, pushReq.High); err != nil {
				fmt.Fprintln(os.Stderr, "walkie: push:", err)
			}
		}
		if unread {
			ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
			defer cancel()
			if err := s.withApp(ctx, func() error { return s.wa.MarkUnread(ctx, to, id) }); err != nil {
				fmt.Fprintln(os.Stderr, "walkie: mark unread:", err)
			}
		}
	}
}

// answerThenWork writes the answer, then starts the work that waits for it. The work gets its
// own goroutine, so the connection closes at once and the next request is not held up. The work
// is counted before the answer goes out: the sender may Wait the moment it reads the answer. It
// runs even when the answer cannot be written, because the message is already sent.
func (s *server) answerThenWork(conn net.Conn, resp daemonapi.Response) {
	if resp.AfterAnswer == nil {
		json.NewEncoder(conn).Encode(resp)
		return
	}
	s.posts.Add(1)
	json.NewEncoder(conn).Encode(resp)
	go func() {
		defer s.posts.Done()
		resp.AfterAnswer()
	}()
}

// errAppBusy is the answer when a request's time runs out while another app state change has the turn.
var errAppBusy = errors.New("timed out waiting for the app state lock")

// withApp runs one app state change when it is its turn. It must never run under s.mu: a
// request holding s.mu while it waits here would stall every request behind a slow mark.
func (s *server) withApp(ctx context.Context, call func() error) error {
	if ctx.Err() != nil {
		return errAppBusy
	}
	select {
	case s.appMu <- struct{}{}:
	case <-ctx.Done():
		return errAppBusy
	}
	defer func() { <-s.appMu }()
	return call()
}

// handleLocked answers a request under s.mu. When the request has a slow WhatsApp part, it
// returns that part as after instead of running it, so handleCtx can run it with s.mu let go.
func (s *server) handleLocked(ctx context.Context, r wire.Request) daemonapi.Response {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return daemonapi.Fail("NOT SENT: timed out waiting for the walkie daemon")
	}
	link := s.linkStatus()
	// A bare status asks about the link; with a session number it sets that session's pin.
	if r.Cmd == "status" && r.To == "" {
		if link != "" {
			return daemonapi.Response{OK: true, Status: link, Parts: map[string]string{"telemetry": s.telemetryPart()}}
		}
		// The capability tells a caller this daemon fences group creation, so it may create.
		return daemonapi.Response{OK: true, Status: "linked", Parts: map[string]string{"group_create": "1", "telemetry": s.telemetryPart()}}
	}
	// Terminal work reaches the board with no WhatsApp at all, so the link does not matter.
	if r.Cmd == "boardturn" {
		return peers.BoardTurn(s.dir, r)
	}
	if link != "" {
		// A file refused here took its slot before the upload; it never went, so the slot comes back.
		s.limit.GiveBack(r)
		return daemonapi.RefuseLink(link)
	}
	set, community, err := clienv.GroupsIn(s.dir)
	if err != nil {
		s.limit.GiveBack(r)
		return daemonapi.Fail("NOT SENT: cannot read state/groups: " + err.Error())
	}
	to := r.To
	switch r.Cmd {
	case "status":
		return s.setStatus(ctx, r, set)
	case "turnend":
		return s.endTurn(r)
	case "endheld":
		return s.endHeld(r)
	case "codexexit":
		return daemonapi.Response{After: func() daemonapi.Response { return s.codexExit.admit(ctx, r) }}
	case "codexexitstatus":
		return daemonapi.Response{After: func() daemonapi.Response { return s.codexExit.status(r.To) }}
	case "onboarding":
		account, _ := s.wa.Self()
		return outbound.OnboardingInfo(s.dir, account, r.To)
	case "note-self":
		// r.To is never read: the text goes to the account's own chat and nowhere else.
		return s.noteSelf(ctx, r.Text)
	case "send", "senddoc", "sendimage":
		resp := s.sendNoted(ctx, r, to, set)
		// The board follows the agent's own sends; it never changes the send's answer.
		if note := peers.RecordBoard(s.dir, r, to, resp); note != "" {
			resp = peers.WithPart(resp, "note", note)
		}
		return resp
	case "codexreset":
		if !statedir.SessionNumber.MatchString(r.To) {
			return daemonapi.Fail("not a session number")
		}
		n, _ := strconv.Atoi(r.To)
		return daemonapi.Response{After: func() daemonapi.Response { return s.acceptCodexRecovery(n, r.CallerPID) }}
	case "deliverresume":
		// walkie resume from a caller that is not the owner: type the resume into the owner's
		// pane once it is idle. Everything but the idle screen is checked now, so the caller
		// hears a refusal at once.
		if !statedir.SessionNumber.MatchString(r.To) {
			return daemonapi.Fail("not a session number")
		}
		n, _ := strconv.Atoi(r.To)
		// The pane checks call the terminal, so they run once s.mu is let go.
		return daemonapi.Response{After: func() daemonapi.Response {
			if why, ok := s.acceptDelivery(n); !ok {
				return daemonapi.Fail(why)
			}
			return daemonapi.Response{OK: true}
		}}
	case "orderdrop":
		// A detached watcher parked this order, so it leaves the record with ⚠️. An unknown
		// session or id changes nothing.
		if !statedir.SessionNumber.MatchString(r.To) {
			return daemonapi.Fail("not a session number")
		}
		n, _ := strconv.Atoi(r.To)
		s.dropOrder(n, r.Text)
		return daemonapi.Response{OK: true}
	case "settle":
		if !statedir.SessionNumber.MatchString(r.To) {
			return daemonapi.Fail("not a session number")
		}
		n, _ := strconv.Atoi(r.To)
		s.settleReactions(n)
		return daemonapi.Response{OK: true}
	case "delivered":
		// A watcher put a batch in the agent's hands. Parts["ids"] is the ids of the batch's
		// ORDER and REACTION items, joined with commas (a WhatsApp id never holds one). An unknown id or one
		// already recorded changes nothing.
		if !statedir.SessionNumber.MatchString(r.To) {
			return daemonapi.Fail("not a session number")
		}
		n, _ := strconv.Atoi(r.To)
		if err := s.deliveredOrders(n, strings.Split(r.Parts["ids"], ",")); err != nil {
			return daemonapi.Fail("delivered: " + err.Error())
		}
		return daemonapi.Response{OK: true}
	case "mkcommunity":
		live, resp := s.simpleCommunity(ctx, set, community)
		if !resp.OK {
			return resp
		}
		if live != "" {
			return daemonapi.Response{OK: true, ID: live}
		}
		return s.createGroup(ctx, r, set, community, community, true)
	case "mkgroup":
		// A free parked group saves a create. A session with no workspace takes one in the
		// shared community, and the community check below is not needed: it could make a
		// group or meet a cooldown while a parked group waits. createAfterNoParked runs that
		// check itself when no parked group can be used.
		if parking.ParkedWaiting(s.dir) {
			return daemonapi.Response{After: func() daemonapi.Response { return s.groupFromParked(ctx, r, "") }}
		}
		// A session group made under a community the phone deleted fails with 404, so a dead
		// one is made again before the group is created.
		live, resp := s.simpleCommunity(ctx, set, community)
		if !resp.OK {
			return resp
		}
		if live != "" {
			community = live
		}
		return s.createGroup(ctx, r, set, community, community, false)
	case "workspaceprovision":
		return s.provisionWorkspace(ctx, r, set)
	case "workspacegroup":
		return s.workspaceGroup(ctx, r, set, community)
	case "adoptgroup":
		return s.adoptGroup(ctx, r)
	case "workspacebind":
		return s.workspaceBind(ctx, r)
	case "groupphoto":
		return chatgroups.GroupPhoto(ctx, s.wa, s.dir, r, set)
	case "attachgroup":
		return s.attachGroup(r)
	case "namesession":
		return s.nameSession(r)
	case "peersend":
		return s.peerSend(ctx, r)
	case "workspaceagent":
		return wsops.WorkspaceAgent(ctx, s.dir, r)
	case "agentstop":
		return wsops.ManagedStop(ctx, s.dir, r)
	case "takeoverstop":
		return s.takeoverStop(ctx, r)
	case "takeoverdone":
		return s.takeoverDone(r)
	case "sessionstarted":
		return s.sessionStarted(r)
	case "groupcreate":
		// Status and resolution run under the same lock as everything else: reading the guard
		// or resolving an attempt must never race a create.
		guard := chatgroups.NewCreationStore(s.dir, s.phone)
		if r.Text == "status" || r.Text == "" {
			answer, err := guard.Answer()
			if err != nil {
				return daemonapi.Fail("the group creation guard is unreadable: " + brief.Line(err.Error()))
			}
			return daemonapi.Response{OK: true, Status: answer.BlockedUntil, ID: answer.Attempt, Parts: map[string]string{
				"operation":        answer.Operation,
				"name":             answer.Name,
				"group":            answer.GroupID,
				"phase":            answer.Phase,
				"detail":           answer.Detail,
				"step":             answer.Step,
				"limit":            answer.Limit,
				"hour_creates":     answer.HourCreates,
				"hour_limit":       answer.HourLimit,
				"day_creates":      answer.DayCreates,
				"day_limit":        answer.DayLimit,
				"count_unreadable": answer.CountUnreadable,
			}}
		}
		return wsops.ResolveCreation(ctx, s.wa, s.dir, r, guard, set, community)
	case "groupregistered":
		// The caller confirms the group an attempt returned is durably registered. Only the
		// exact open attempt clears: a stale or wrong confirmation leaves it unresolved.
		guard := chatgroups.NewCreationStore(s.dir, s.phone)
		if err := guard.Finish(r.To); err != nil {
			return daemonapi.Fail(err.Error())
		}
		return daemonapi.Response{OK: true}
	case "invitelink":
		if !set[to] {
			return daemonapi.Fail("not a group walkie made")
		}
		link, err := s.wa.InviteLink(ctx, to)
		if err != nil {
			return daemonapi.Fail(err.Error())
		}
		return daemonapi.Response{OK: true, ID: link}
	case "joinedgroups":
		// Doctor asks which recorded groups WhatsApp no longer has. The read is slow, so it runs
		// once s.mu is let go.
		return daemonapi.Response{After: func() daemonapi.Response { return wsops.JoinedGroupsAnswer(ctx, s.wa, s.dir) }}
	case "markunread":
		// The same targets as send: a message the dispatcher sends to its Announcement must
		// show as new on the phone too, and the Announcement is not in state/groups.
		if parkedNow(s.dir)[to] || (!delivery.AllowedTarget(to, set) && delivery.ReadSessions(s.dir, time.Now()).Channel[to] == 0) {
			return daemonapi.Fail("not a group walkie made")
		}
		return daemonapi.Response{After: func() daemonapi.Response {
			if err := s.withApp(ctx, func() error { return s.wa.MarkUnread(ctx, to, r.Text) }); err != nil {
				return daemonapi.Fail(err.Error())
			}
			return daemonapi.Response{OK: true}
		}}
	case "park":
		return s.parkLocked(ctx, r, set, community)
	case "parkedbound":
		// The session saved the taken group as its own, so its claim is over.
		if err := parking.DropClaim(s.dir, to); err != nil {
			return daemonapi.Fail("cannot end the claim of " + to + ": " + brief.Line(err.Error()))
		}
		return daemonapi.Response{OK: true}
	case "parkedreturn":
		// The start that took this group failed, so the group goes back to the parked list.
		return daemonapi.Response{After: func() daemonapi.Response {
			if err := s.giveBack(ctx, to); err != nil {
				return daemonapi.Fail("group " + to + " was not returned to the parked list: " + brief.Line(err.Error()))
			}
			return daemonapi.Response{OK: true, Status: "parked"}
		}}
	case "parkedleave":
		// A workspace remove sends this before its community goes. With no community it could
		// only match groups in no community, which belong to no workspace.
		if strings.TrimSpace(to) == "" {
			return daemonapi.Fail("parkedleave needs the community of the workspace")
		}
		// The leaves run with s.mu let go, since parkMu comes before it.
		return daemonapi.Response{After: func() daemonapi.Response { return s.leaveParkedOf(ctx, to) }}
	case "takeparked":
		// The WhatsApp steps run with s.mu let go, like a park.
		return daemonapi.Response{After: func() daemonapi.Response { return s.takeParked(ctx, r.To) }}
	case "leave":
		// A parked group waits for a later session, so an old record must never leave it. A list
		// nobody can read cannot prove the group is not in it.
		// The one way out is a workspace remove: its community goes away, so the group would
		// stay behind with nobody to take it.
		parked, err := parking.HasParked(s.dir, to)
		parkedOut := parked && r.ParkedLeave != ""
		if parked && !parkedOut {
			return daemonapi.Fail("the group is parked for a later session, so it is never left")
		} else if err != nil && !r.ParkFallback {
			return daemonapi.Fail("cannot read the parked list, so " + to + " is not left: " + brief.Line(err.Error()))
		}
		// A start that took the group is still dressing it for a new session.
		if claimed, err := parking.HasClaim(s.dir, to); claimed {
			return daemonapi.Fail("the group is taken by a starting session, so it is never left")
		} else if err != nil && !r.ParkFallback {
			return daemonapi.Fail("cannot read the parked claims, so " + to + " is not left: " + brief.Line(err.Error()))
		}
		// A group walkie made and has not left yet, or one it already left: a retry after
		// a failed chat delete arrives with the group only in state/left-groups.
		left, err := clienv.LeftGroups(s.dir)
		if err != nil {
			return daemonapi.Fail("cannot read state/left-groups: " + err.Error())
		}
		// An Announcement belongs to its workspace, not to the session closing next to it.
		// The one way out is a workspace that is being removed: its record carries Removing.
		// Provisioning keeps the Announcement only in that record, never in state/groups,
		// so the record is what makes it a group walkie made.
		ws, isAnn, annErr := chatgroups.AnnouncementWorkspace(s.dir, to)
		removingAnn := annErr == nil && isAnn && ws.Removing
		// A record can be edited by hand. So before the first leave of an Announcement that is
		// not in state/groups, WhatsApp must say it is the default group of the record's community.
		if removingAnn && !set[to] && !left[to] {
			d, ok := s.wa.(wsops.GroupDirectory)
			if !ok {
				return daemonapi.Fail("this WhatsApp connection cannot check the Announcement, so it is not left")
			}
			facts, err := d.GroupFacts(ctx, to)
			if err != nil {
				return daemonapi.Fail("cannot tell whether " + to + " is the workspace Announcement, so it is not left: " + brief.Line(err.Error()))
			}
			if ws.Community == "" || facts.Parent != ws.Community || !facts.Default {
				return daemonapi.Fail(lifecycle.NotMadeRefusal)
			}
		}
		// The community and anything that is not a group id are never cleaned up, even when a
		// hand-edited state/left-groups names them.
		if (!set[to] && !left[to] && !removingAnn && !parkedOut) || to == community || !strings.HasSuffix(to, "@g.us") {
			return daemonapi.Fail(lifecycle.NotMadeRefusal)
		}
		if annErr != nil {
			return daemonapi.Fail("cannot tell whether this is a workspace Announcement, so it is not left: " + brief.Line(annErr.Error()))
		}
		if isAnn && !ws.Removing {
			return daemonapi.Fail("the Announcement of a workspace is never left")
		}
		// Recorded before the leave: a leave that went through must never be repeated only
		// because its own record could not be written afterwards.
		recorded := left[to]
		if !recorded {
			left[to] = true
			if err := clienv.SaveLeftGroups(s.dir, left); err != nil {
				return daemonapi.Fail("cannot record the leave of " + to + ": " + err.Error())
			}
		}
		var note string
		if set[to] || removingAnn || parkedOut {
			joined := true
			if recorded {
				// Recorded as left yet still listed as live: an earlier try may have left the
				// group before its live entry was saved. Ask the account which one it is.
				list, err := wsops.JoinedGroups(ctx, s.wa)
				if err != nil {
					return daemonapi.Fail("cannot tell whether " + to + " was left: " + err.Error())
				}
				_, joined = list[to]
			}
			if joined {
				// The community goes away once its Announcement is left, so that one is not unlinked.
				// A parked group may sit in a workspace community, which its entry names.
				from := community
				if parkedOut {
					from = r.ParkedLeave
				}
				if from != "" && !isAnn {
					if err := s.wa.UnlinkGroup(ctx, from, to); err != nil {
						note = "the community still lists it: " + err.Error()
					}
				}
				if err := s.wa.Leave(ctx, to); err != nil {
					return daemonapi.Fail(err.Error())
				}
			}
			if set[to] {
				delete(set, to)
				if err := clienv.SaveGroups(s.dir, set, community); err != nil {
					return daemonapi.Fail("left " + to + " but not saved: " + err.Error())
				}
			}
		}
		// An exit word from a session with no bound Announcement leaves its last line in the
		// chat, so that chat stays for the user to read.
		if r.Parts["keep-chat"] == "yes" {
			return daemonapi.Response{OK: true, Status: note}
		}
		// WhatsApp cannot delete a group, so the empty chat is removed from the user's chat list;
		// the delete syncs to the phone. Only a group walkie made gets here.
		// The leave is saved already, so the delete runs after s.mu is let go. A request that
		// slips in between can at worst send one more delete of the same chat.
		return daemonapi.Response{After: func() daemonapi.Response {
			deleteErr := s.withApp(ctx, func() error { return s.wa.DeleteChat(ctx, to) })
			// The community-unlink message can reach the phone after the delete and bring the chat
			// back, so the delete goes out once more a little later, on its own.
			go s.deleteAgainLater(to)
			if deleteErr != nil {
				// Not success: the recorded leave and the session's group id stay, so the caller
				// asks again and only the chat delete is repeated.
				why := "left " + to + ", but the chat is still on the phone: " + deleteErr.Error()
				if note != "" {
					why += "; " + note
				}
				return daemonapi.Fail(why)
			}
			if note != "" {
				note = "left, but " + note
			}
			return daemonapi.Response{OK: true, Status: note}
		}}
	case "recover":
		// Asks the phone for a fresh copy of both app state collections, one after the other,
		// in one app state turn and with s.mu let go, since each can wait 15 s for the phone.
		return daemonapi.Response{After: func() daemonapi.Response {
			parts, all := []string{}, true
			err := s.withApp(ctx, func() error {
				for _, name := range []appstate.WAPatchName{appstate.WAPatchRegularHigh, appstate.WAPatchRegularLow} {
					if err := s.wa.Recover(ctx, name); err != nil {
						parts, all = append(parts, string(name)+" no answer"), false
					} else {
						parts = append(parts, string(name)+" recovered")
					}
				}
				return nil
			})
			if err != nil {
				return daemonapi.Fail(err.Error())
			}
			if !all {
				return daemonapi.Fail(strings.Join(parts, "; "))
			}
			return daemonapi.Response{OK: true, Status: strings.Join(parts, "; ")}
		}}
	case "deleteleft":
		left, err := clienv.LeftGroups(s.dir)
		if err != nil {
			return daemonapi.Fail("cannot read state/left-groups: " + err.Error())
		}
		ids := make([]string, 0, len(left))
		for id := range left {
			// Only a group left for good: never a live group, the community or anything not a group.
			if !set[id] && id != community && strings.HasSuffix(id, "@g.us") {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		// The deletes run after s.mu is let go. Each one takes its own app state turn, so a
		// mark does not wait for the whole list.
		return daemonapi.Response{After: func() daemonapi.Response {
			var failed, skipped []string
			for i, id := range ids {
				err := s.withApp(ctx, func() error { return s.wa.DeleteChat(ctx, id) })
				// Out of time before this delete started: it and the rest were never tried,
				// so they are not failures.
				if errors.Is(err, errAppBusy) {
					skipped = ids[i:]
					break
				}
				if err != nil {
					failed = append(failed, id)
				}
			}
			deleted := len(ids) - len(failed) - len(skipped)
			if len(failed) == 0 && len(skipped) == 0 {
				return daemonapi.Response{OK: true, Status: fmt.Sprintf("deleted %d", deleted)}
			}
			why := fmt.Sprintf("deleted %d of %d", deleted, len(ids))
			if len(failed) > 0 {
				why += "; failed: " + strings.Join(failed, " ")
			}
			if len(skipped) > 0 {
				why += "; skipped (no time): " + strings.Join(skipped, " ")
			}
			return daemonapi.Fail(why)
		}}
	}
	return daemonapi.Fail("unknown command " + r.Cmd)
}

// handleSend sends one text or file to an allowed chat, or queues it. It runs under s.mu.
func (s *server) handleSend(ctx context.Context, r wire.Request, to string, set map[string]bool) daemonapi.Response {
	// A workspace channel is a send target too: its worker groups and a bound Announcement.
	// One read of the sessions serves the check here and the echo record below.
	st := delivery.ReadSessions(s.dir, time.Now())
	if parkedNow(s.dir)[to] || (!delivery.AllowedTarget(to, set) && st.Channel[to] == 0) {
		s.limit.GiveBack(r)
		return daemonapi.Fail("NOT SENT: target not allowed")
	}
	if r.Cmd != "send" && r.Media == nil {
		s.limit.GiveBack(r)
		return daemonapi.Fail("NOT SENT: file was not uploaded")
	}
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < sendBudget {
		s.limit.GiveBack(r)
		return daemonapi.Fail("NOT SENT: too little time left, send again")
	}
	if r.Parts["feedback-invite"] == "1" {
		n := delivery.SessionOfChat(st, to)
		binding, err := outbound.FeedbackBinding(statedir.SessionDir(s.dir, n))
		if n != 0 && err == nil {
			account, _ := s.wa.Self()
			r.Parts["invite-binding"] = binding
			r.Parts["invite-account"] = account
		}
	}
	now := time.Now()
	// An agent's plain text is routine progress: the chat takes another only after five
	// minutes. A start report, a blocker, an answer, an emergency and a requested file go
	// at once, and walkie's own notices never wait.
	routine := orderbook.AgentText(r) && !orderbook.ProgressExempt(r) && r.Parts["start"] != "1"
	// The user asked "?" and waits for this answer. Holding it back would leave the status
	// open, and the session would look busy for good.
	if routine && s.orders.HasOpenStatus(s.dir, delivery.SessionOfChat(st, to), to) {
		routine = false
	}
	if orderbook.AgentText(r) {
		cadence := orderbook.ProgressClock()
		// A start report answers its order once, but only while it is the whole message.
		if r.Parts["start"] == "1" && !orderbook.ProgressExempt(r) {
			ok, err := orderbook.StartAllowed(s.dir, to)
			if err != nil {
				// A lost record must not keep the user's start report back.
				fmt.Fprintln(os.Stderr, "walkie: progress:", err)
				ok = true
			}
			if !ok {
				return orderbook.SuppressedProgress("start", 0, cadence)
			}
		} else if routine {
			ok, wait, err := orderbook.ProgressAllowed(s.dir, to, cadence)
			if err != nil {
				return daemonapi.Fail("NOT SENT: progress cadence: " + brief.Line(err.Error()))
			}
			if !ok {
				return orderbook.SuppressedProgress("progress", wait, cadence)
			}
		}
	}
	if r.Cmd == "send" {
		// A text that cannot go now waits in the outbox instead of being refused. Routine
		// progress never waits: a message the user reads later is not progress.
		if s.mustWait(now, to) {
			if routine {
				return orderbook.SuppressedProgress("progress", 0, orderbook.ProgressClock())
			}
			// The orders a queued answer will close are the ones open now that the agent read.
			var waiting []orderbook.OpenOrder
			var left []string
			if n := delivery.SessionOfChat(st, to); orderbook.CloseEmojis[r.Parts["close"]] != "" && n != 0 {
				waiting, left = s.orders.Closable(s.dir, n)
			}
			resp := s.queueText(r, st, to, now, waiting)
			resp = withHeld(withClosed(r, resp, len(waiting), left), holdsDone(s.dir, r, delivery.SessionOfChat(st, to), waiting))
			resp = orderbook.AcceptProgress(s.dir, r, to, resp, orderbook.ProgressClock())
			if orderbook.AgentText(r) && resp.OK && resp.Status == "queued" {
				// The window starts when the outbox sends it, about at its ETA.
				resp = orderbook.WithNextProgress(resp, s.out.QueuedETA(s.limit, now, to).Add(orderbook.ProgressWindow))
			}
			return resp
		}
	} else if r.SlotAt.IsZero() {
		// A file that queueFileIfWaiting let go already holds its slot.
		if ok, why := s.takeSlot(now, to); !ok {
			return daemonapi.Fail("NOT SENT: rate limit (" + why + ")")
		}
	}
	// The id is picked here, so a send that times out can still name the message it may have sent.
	id := s.wa.NewID()
	n := delivery.SessionOfChat(st, to)
	// The echo of a group message comes back before any answer, so the daemon lists the
	// id for its session first: its own group for a session group, its bound dispatcher
	// for an Announcement. Otherwise the echo would reach that session as an order, and
	// a picture's echo as an [image] order.
	if n != 0 {
		if err := delivery.RegisterSent(filepath.Join(s.dir, "sessions", strconv.Itoa(n)), id); err != nil {
			// Nothing went out, so the slot mustWait took comes back.
			if r.Cmd == "send" {
				s.limit.GiveBack(wire.Request{To: to, SlotAt: now.Round(0)})
			} else {
				s.limit.GiveBack(r)
			}
			return daemonapi.Fail("NOT SENT: cannot register message: " + err.Error())
		}
	}
	// An answer that ends an order (--done or --ask) quotes it and closes it.
	var closing []orderbook.OpenOrder
	var left []string
	if r.Cmd == "send" && orderbook.CloseEmojis[r.Parts["close"]] != "" && n != 0 {
		closing, left = s.orders.Closable(s.dir, n)
	}
	hold := holdsDone(s.dir, r, n, closing)
	resp := s.sendMessage(ctx, r, st, to, id, n, closing, hold)
	resp = withHeld(withClosed(r, resp, len(closing), left), hold)
	return orderbook.AcceptProgress(s.dir, r, to, resp, orderbook.ProgressClock())
}

// withClosed tells a closing send how many orders it closed, and which it left open because
// the agent may not have read them, so the agent sees what its answer ended. Any other send,
// and one that did not go out, gets nothing.
func withClosed(r wire.Request, resp daemonapi.Response, closed int, left []string) daemonapi.Response {
	if r.Cmd != "send" || orderbook.CloseEmojis[r.Parts["close"]] == "" || !resp.OK {
		return resp
	}
	parts := make(map[string]string, len(resp.Parts)+1)
	for k, v := range resp.Parts {
		parts[k] = v
	}
	parts["closed"] = strconv.Itoa(closed)
	if len(left) > 0 {
		parts["left"] = strings.Join(left, ",")
	}
	resp.Parts = parts
	return resp
}

// docMime names the type of a document for WhatsApp. The phone shows a page preview only for a
// type it knows, so a PDF says it is a PDF. Any other file stays a plain byte stream.
func docMime(name string) string {
	if strings.EqualFold(filepath.Ext(name), ".pdf") {
		return "application/pdf"
	}
	return "application/octet-stream"
}

// sendMessage sends one message whose id and session are already known, then closes the
// orders it answers and moves the 💭. A direct send and a send that waited in the outbox both
// go through here, so they behave the same. closing holds the orders this answer ends. hold
// says the answer keeps their 💭 until the turn ends (see holdsDone); the caller decides it.
func (s *server) sendMessage(ctx context.Context, r wire.Request, st delivery.SessionState, to, id string, n int, closing []orderbook.OpenOrder, hold bool) daemonapi.Response {
	var err error
	closeEmoji := orderbook.CloseEmojis[r.Parts["close"]]
	// Only the agent's own text moves the 💭; walkie's notices and files leave it where it is.
	moves := r.Cmd == "send" && r.Parts["progress"] == "move"
	if r.Cmd == "sendimage" {
		_, err = s.wa.SendImage(ctx, to, r.Media.Pic, r.Parts["caption"], r.Media.Up, id)
	} else if r.Cmd == "senddoc" {
		_, err = s.wa.SendDoc(ctx, to, r.Media.Name, docMime(r.Media.Name), r.Parts["caption"], r.Media.Up, id)
	} else {
		var secret []byte
		if st.Announcement[to] != 0 {
			var secretErr error
			if secret, secretErr = chatgroups.AnnouncementSecret(); secretErr != nil {
				return daemonapi.Fail("NOT SENT: cannot make a message secret: " + brief.Line(secretErr.Error()))
			}
		}
		quoted := false
		ref, hasRef := outbound.FeedbackQuote(s.dir, s.selfJID(), r)
		if !hasRef {
			ref, hasRef = sideQuestionQuote(s.selfJID(), r)
		}
		if newest, ok := orderbook.NewestOrder(closing, to); ok && !hasRef {
			ref, hasRef = wire.QuoteRef{ID: newest.ID, Text: newest.Text, Sender: s.selfJID()}, true
		}
		if hasRef {
			_, err = s.wa.SendTextQuote(ctx, to, r.Text, id, ref, secret)
			// Only a plain refusal is sent again without the quote: after a timeout the
			// answer may already be there, and it must never land twice.
			quoted = err == nil || ctx.Err() != nil || !chatgroups.ExplicitRejection(err)
		}
		if !quoted && secret != nil {
			_, err = s.wa.SendTextSecret(ctx, to, r.Text, id, secret)
		} else if !quoted {
			_, err = s.wa.SendTextID(ctx, to, r.Text, id)
		}
	}
	// An answer that went out, or may have, ends the orders it answers. A NOT SENT ends none.
	// The closing emoji goes on the answer itself only when it surely arrived. After a timeout
	// it goes where each 💭 is, a message the user surely has.
	switch {
	case len(closing) > 0 && hold && (err == nil || ctx.Err() != nil):
		s.holdAnswer(n, closing, id, to, err == nil && moves)
	case len(closing) > 0 && err == nil && moves:
		s.closeOrdersAt(n, closeEmoji, closing, id, to)
	case len(closing) > 0 && (err == nil || ctx.Err() != nil):
		s.closeOrders(n, closeEmoji, closing)
	case closeEmoji == "" && err == nil && moves && n != 0:
		s.moveThinking(n, to, id)
		s.answerStatus(n, to, id)
	}
	if r.Parts["ask"] == "1" && (err == nil || ctx.Err() != nil || !chatgroups.ExplicitRejection(err)) {
		account, _ := s.wa.Self()
		outbound.FeedbackQuestion(s.dir, account, n, id)
	}
	// The deadline ran out while WhatsApp had the message, so it may be delivered. No NOT SENT,
	// or the caller would send it again. The id goes back so the caller can list it as sent.
	if err != nil && ctx.Err() != nil {
		// The push still goes, so a question is not lost. The mark is skipped: the message may
		// not exist. A queued item takes its own path for this (keepUnclear).
		return daemonapi.Response{ID: id, Error: "no answer from WhatsApp in time; the message may have gone out", AfterAnswer: s.afterSend(to, "", wire.Request{Push: r.Push})}
	}
	if err != nil {
		return daemonapi.Fail("NOT SENT: " + err.Error())
	}
	after := s.afterSend(to, id, r)
	followup := s.prepareFeedbackInvite(ctx, r, to, n, closing)
	if followup == nil {
		followup = s.prepareOnboarding(ctx, r, to, n, closing)
	}
	if tip := followup; tip != nil {
		prior := after
		after = func() {
			if prior != nil {
				prior()
			}
			tip()
		}
	}
	return daemonapi.Response{OK: true, ID: id, AfterAnswer: after}
}

// mustWait says whether a text for this chat has to wait in the outbox. It waits when its
// group already has sends waiting, when another group waits only for a slot this send would
// take, or when a cap or its own share is full. Only the last check takes a slot, and only
// when the send may go.
func (s *server) mustWait(now time.Time, to string) bool {
	if s.othersWait(now, to) {
		return true
	}
	ok, _ := s.takeSlot(now, to)
	return !ok
}

// othersWait says whether older sends wait that this one must not pass: in its own group, or
// in a group that waits only for a slot this send would take.
func (s *server) othersWait(now time.Time, to string) bool {
	if s.holdSends[to] || s.out.Count(to) > 0 {
		return true
	}
	groups, _ := s.out.Groups()
	for _, g := range groups {
		// A group whose own share is full waits for that share, not for the slot this send takes.
		// One whose first item waits for a later retry, or is held for a clear, cannot take the
		// slot now either, so it holds nobody back.
		if g != to && !s.limit.ShareFull(now, g) && !s.clearing[g] && s.out.FirstReady(g, now) {
			return true
		}
	}
	return false
}

// queueText puts a text in the outbox. Its id is made now, so the agent can name it and a
// reaction on it still finds the session. An answer marks the orders it will close, so the
// Stop hook counts them as answered while the phone still shows the 💭.
func (s *server) queueText(r wire.Request, st delivery.SessionState, to string, now time.Time, waiting []orderbook.OpenOrder) daemonapi.Response {
	id := s.wa.NewID()
	n := delivery.SessionOfChat(st, to)
	var closes []string
	if orderbook.CloseEmojis[r.Parts["close"]] != "" && n != 0 {
		for _, o := range waiting {
			closes = append(closes, o.ID)
		}
	}
	// An emergency must reach the phone now, so its push goes at once and the queued send
	// carries none, or the phone would buzz twice.
	var pushNow *wire.PushRequest
	if r.Parts["emergency"] != "" && r.Push != nil {
		pushNow, r.Push = r.Push, nil
	}
	// A text whose file comes right after it needs room for both, or the text would wait
	// while its file is refused.
	room := 1
	if r.Parts["with_file"] != "" {
		room = 2
	}
	// A permission prompt's guard cannot mark a message that is still queued, so the send marks it.
	r.Unread = r.Unread || r.Parts["unread_if_queued"] != ""
	it, err := s.out.AddWithRoom(delivery.OutboxItem{ID: id, Kind: delivery.OutboxText, Req: r, Closes: closes, Queued: now, After: r.Parts["after"]}, nil, room)
	if errors.Is(err, delivery.ErrQueueFull) {
		return daemonapi.Fail("NOT SENT: queue full")
	}
	if err != nil {
		return daemonapi.Fail("NOT SENT: cannot queue: " + brief.Line(err.Error()))
	}
	if n != 0 {
		if err := delivery.RegisterSent(filepath.Join(s.dir, "sessions", strconv.Itoa(n)), id); err != nil {
			s.out.Remove(it)
			return daemonapi.Fail("NOT SENT: cannot register message: " + err.Error())
		}
	}
	if len(closes) > 0 {
		if err := s.orders.MarkQueuedAnswer(s.dir, n, closes, id); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: outbox: cannot mark the queued answer:", err)
		}
	}
	s.wakeOutbox()
	resp := daemonapi.Response{OK: true, ID: id, Status: "queued", Parts: map[string]string{"eta": s.out.QueuedETA(s.limit, now, to).Format("15:04")}}
	if pushNow != nil {
		resp.AfterAnswer = s.afterSend(to, "", wire.Request{Push: pushNow})
	}
	return resp
}

// deleteAgainLater sends the second chat delete of a left group, so a chat the phone brings
// back while the leave settles goes too. Its failure is only logged: the caller already has
// its answer, and a failed foreground delete was reported there.
func (s *server) deleteAgainLater(jid string) {
	time.Sleep(s.deleteAgain)
	// Only for the account walkie is set up for, checked under the same lock as a request.
	// The group was left, so it is no longer in state/groups; the leave already checked it was ours.
	s.mu.Lock()
	ours := s.ours()
	s.mu.Unlock()
	if !ours {
		return
	}
	ctx, cancel := context.WithTimeout(withRecoveryBudget(context.Background()), daemonapi.RequestTimeout)
	defer cancel()
	if err := s.withApp(ctx, func() error { return s.wa.DeleteChat(ctx, jid) }); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: second chat delete failed:", err)
	}
}

// onPaired runs after a link. A link to any account but the setup number is undone at once.
func (s *server) onPaired(user string) {
	s.mu.Lock()
	if delivery.DigitsOnly(user) == s.phone {
		s.mu.Unlock()
		return
	}
	s.wrong = true
	note := "walkie: linked to another account, unlinked"
	if err := s.wa.Unlink(); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: unlink of another account failed:", err)
		note = "walkie: linked to another account, unlink failed; remove it on that phone"
	}
	s.mu.Unlock()
	// The push can wait for its whole timeout, so it goes out with s.mu let go. Requests
	// already refuse, because wrong is set. It still goes before the exit.
	s.notify(note)
	// Stop either way: launchd starts a fresh daemon, which pairs the setup number again.
	s.exit(1)
}

// onLoggedOut tells the watcher through the inbox, forgets the dead session and stops.
// launchd starts the daemon again, and with no session stored, startup asks a fresh code.
// The session is forgotten here, not left to whatsmeow, which may not be done before exit.
func (s *server) onLoggedOut() {
	// A chat worker writes the inbox under s.mu too. Forgetting clears who is linked, which
	// every request reads under s.mu, so both wait their turn.
	s.mu.Lock()
	delivery.AppendInbox(s.dir, wire.InMsg{Kind: "linkdropped", Time: time.Now().Unix()})
	err := s.wa.ForgetSession()
	// With no link WhatsApp cannot tell walkie that the user took a scheduled message back.
	heldErr := delivery.ForgetScheduled(s.dir)
	s.mu.Unlock()
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: forget session:", err)
	}
	if heldErr != nil {
		fmt.Fprintln(os.Stderr, "walkie: forget scheduled messages:", heldErr)
	}
	s.exit(1)
}

// onMessage writes a message to the inbox only when it is from one of the groups
// walkie made. Every other chat is dropped here and never reaches the disk.
func (s *server) onMessage(m wire.InMsg) {
	keep, st := s.keepMessage(m.Chat)
	if !keep {
		if st.NotKept {
			s.tellNotKept(m.Chat)
			return
		}
		// A parked group is not one of walkie's groups, so every message there is dropped,
		// except the owner's /start that starts a session in it.
		s.catchParkedStart(m)
		return
	}
	if m.Other {
		logOther(m)
		return
	}
	if s.movedGroupAnswer(m, st) {
		return
	}
	if s.answerHelp(m, st) {
		return
	}
	if s.catchRename(m, st) {
		return
	}
	if s.catchContextWords(m, st) {
		return
	}
	if s.holdMessage(m, st) {
		return
	}
	if s.catchExit(m, st) {
		return
	}
	if s.catchStart(m, st) {
		return
	}
	if s.catchTakeover(m, st) {
		return
	}
	if s.attachAnswer(m) {
		return
	}
	if s.pendingAnswer(m) {
		return
	}
	// A message that already answered a prompt came again from the phone. It answers no second one.
	if s.perms.WasAnswered(m.ID) {
		return
	}
	// The user wrote a scheduled message before they could see the prompt that is open now, so it
	// answers none.
	if m.Written == 0 && (s.perms.AnswersPrompt(s.dir, m) || s.answersTypedPrompt(m)) {
		m.Kind = "message"
		s.mu.Lock()
		delivery.AppendInbox(s.dir, m)
		s.mu.Unlock()
		return
	}
	// Downloads run with s.mu let go, so a slow one never holds up a request. They only write
	// under state/media. A message with media runs on its chat's worker, which keeps the chat's
	// events in arrival order. A logout can come during a download; the exit waits for it.
	m.Kind = "message"
	downloaded := m.Image != nil || m.Voice != nil || m.Attachment != nil
	queue.SaveIncomingMedia(s.dir, &m)
	s.mu.Lock()
	if downloaded {
		st = delivery.ReadSessions(s.dir, time.Now())
	}
	if s.acceptFeedback(st, m) {
		s.mu.Unlock()
		return
	}
	if text, ok := queue.SteerOrder(m); ok {
		// Only a session group knows which agent to cut. Elsewhere the text is a normal order.
		if n := st.Group[m.Chat]; n != 0 && text == "" {
			s.mu.Unlock()
			s.wakeReply(n, queue.SteerUsage)
			return
		} else if n != 0 {
			m.Text, m.Steer = text, true
		}
	}
	m.Text = delivery.NamedMentions(st, m.Text)
	delivery.AppendInbox(s.dir, m)
	wakes, news, lost, paused := s.enqueueOrders(st, m)
	var steers []int
	if m.Steer && !lost {
		for _, r := range delivery.Route(st, m) {
			if r.Kind == "ORDER" {
				steers = append(steers, r.N)
			}
		}
	}
	s.mu.Unlock()
	// The cut reads and types into a terminal and replies, so it runs off this inbound worker.
	for _, n := range steers {
		s.background(func() { s.steerCut(n, m.Chat, m.ID) })
	}
	// The send takes s.mu itself, so it runs only once s.mu is let go.
	if lost {
		s.tellNotQueued(m.Chat)
	}
	if paused {
		s.tellPaused(m.Chat)
	}
	// A wake runs resume and talks to WhatsApp, so it starts only once s.mu is let go. A /new
	// types into a terminal and replies, so it runs in the background, off this inbound worker.
	for _, n := range wakes {
		s.wake(n)
	}
	for _, n := range news {
		s.background(func() { s.catchNew(n) })
	}
}

// keepMessage says, under s.mu, whether a message from chat may reach the inbox. It hands back
// the sessions it read, so routing the same message needs no second read.
func (s *server) keepMessage(chat string) (bool, delivery.SessionState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ours() {
		return false, delivery.SessionState{}
	}
	// A park that could not save its records leaves the group named in state/groups or a
	// workspace, so the parked list is read first.
	if parkedNow(s.dir)[chat] {
		return false, delivery.SessionState{}
	}
	set, _, err := clienv.GroupsIn(s.dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: cannot read state/groups:", err)
		// The phone shows the message as delivered, so a session's own group hears it was not
		// kept. The group is known from the session folder, since the groups file is unreadable.
		// A parked group hears nothing, even when a close that failed left its folder.
		if parked, perr := parking.HasParked(s.dir, chat); parked || perr != nil {
			return false, delivery.SessionState{}
		}
		if st := delivery.ReadSessions(s.dir, time.Now()); st.Group[chat] != 0 {
			return false, delivery.SessionState{NotKept: true}
		}
		return false, delivery.SessionState{}
	}
	// A workspace channel is read too: a registered worker group or a bound Announcement. A
	// refused channel is not, so an unbound Announcement never reaches the inbox.
	st := delivery.ReadSessions(s.dir, time.Now())
	return delivery.KeepIncoming(chat, set) || st.Channel[chat] != 0, st
}

// onOrderChange gets the user's edit or delete of a message. It acts only on an order the
// session's queue or delivery record knows. An order that no one holds yet changes in place in
// the queue. One the agent may have gets a new item that says what changed. Any other id, such
// as a reaction, a message of the agent or a stranger's, changes nothing.
func (s *server) onOrderChange(m wire.InMsg) {
	keep, st := s.keepMessage(m.Chat)
	if !keep {
		return
	}
	if m.Other {
		logOther(m)
		return
	}
	// The event is routed like a plain message of the chat, so a chat that routes to no session
	// (a refused channel, a group of no session) is ignored the same way.
	routes := delivery.Route(st, wire.InMsg{Kind: "message", Chat: m.Chat, ID: m.ID, Text: "order change"})
	if len(routes) != 1 {
		return
	}
	n := routes[0].N
	drop := m.Kind == "delete"
	if !drop && strings.TrimSpace(m.Text) == "" {
		// A cleared caption would leave an order with no words. The order stays as it was.
		fmt.Fprintf(os.Stderr, "walkie: ignored an edit of %s to no words in %s\n", m.Target, m.Chat)
		return
	}
	s.mu.Lock()
	var lost bool
	defer func() {
		// The send takes s.mu itself, so it runs only once s.mu is let go.
		s.mu.Unlock()
		if lost {
			s.tellNotQueued(m.Chat)
		}
	}()
	if s.q.ChangePending(s.dir, n, m.Chat, m.Target, drop, m.Text) {
		return
	}
	change, err := s.q.ChangeQueued(s.dir, n, m.Chat, m.Target, drop, m.Text)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: queue:", err)
	}
	if change == queue.QueueChanged || err != nil {
		return
	}
	if change == queue.NotQueued && !delivery.AgentHasOrder(s.dir, n, m.Chat, m.Target) {
		return
	}
	text := "(deleted " + m.Target + "): the user took this order back"
	if !drop {
		text = m.Text + " (edit of " + m.Target + ")"
	}
	item := delivery.Routed{N: n, Chat: m.Chat, Kind: "ORDER", ID: m.ID, Time: m.Time, Text: text}
	// WhatsApp can deliver one event twice. An item with this id queued before, or already
	// handed over, means the agent was told.
	if known, _ := s.q.HoldQueued(s.dir, item); known {
		return
	}
	if err := s.q.Append(s.dir, item); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: queue:", err)
		lost = true
		return
	}
	s.watchForReader(item, m.Chat)
}

// onReaction writes a reaction to the inbox under the same rule as a message: only for one
// of the groups walkie made. A removed reaction (no emoji) is not an answer.
func (s *server) onReaction(m wire.InMsg) {
	if m.Text == "" || m.Target == "" || s.orders.OwnReactionEcho(m.ID) {
		return
	}
	s.mu.Lock()
	if !s.ours() {
		s.mu.Unlock()
		return
	}
	set, _, err := clienv.GroupsIn(s.dir)
	if err != nil {
		s.mu.Unlock()
		return
	}
	st := delivery.ReadSessions(s.dir, time.Now())
	if parkedNow(s.dir)[m.Chat] || (!delivery.KeepIncoming(m.Chat, set) && st.Channel[m.Chat] == 0) {
		s.mu.Unlock()
		return
	}
	if m.Other {
		logOther(m)
		s.mu.Unlock()
		return
	}
	if held, notice := s.q.HoldReaction(s.dir, m, st); held {
		s.mu.Unlock()
		s.holdNotice(m.Chat, notice)
		return
	}
	m.Kind = "reaction"
	delivery.AppendInbox(s.dir, m)
	s.enqueue(st, m)
	s.mu.Unlock()
}

// logOther notes a dropped item from someone else in a session group. It names only the group
// and the message id: never the text, and never the sender's number. The sender's client picks
// the id, so it is quoted: a line break in it cannot start a fake line in the log.
func logOther(m wire.InMsg) {
	fmt.Fprintf(os.Stderr, "walkie: dropped a message from another sender in %s (%q)\n", m.Chat, m.ID)
}

// enqueue routes an item and appends it to each target session's queue.jsonl, where the
// session's watcher takes it from. An item for no session goes nowhere. A resume message for a
// paused session, or one whose wake is running, is not queued, so the agent never reads it as
// an order; its session number comes back instead, for the caller to wake. A /new is not queued
// either; its session number comes back in news.
func (s *server) enqueue(st delivery.SessionState, m wire.InMsg) (wakes, news []int) {
	wakes, news, _, _ = s.enqueueOrders(st, m)
	return wakes, news
}

// enqueueOrders is enqueue that also says whether an item could not be written to a queue. The
// error is logged here; the caller tells the group, once s.mu is let go. paused says an order
// was queued for a paused session whose user was not told yet in this pause.
func (s *server) enqueueOrders(st delivery.SessionState, m wire.InMsg) (wakes, news []int, lost, paused bool) {
	for _, r := range delivery.Route(st, m) {
		r.Steer = m.Steer && r.Kind == "ORDER"
		if s.isWake(m, r) {
			wakes = append(wakes, r.N)
			continue
		}
		if queue.IsNewWord(m, r) {
			news = append(news, r.N)
			continue
		}
		account, _ := s.wa.Self()
		if r.Kind == "ORDER" && !m.Forwarded || r.Kind == "REACTION" && outbound.FeedbackQuestionTarget(s.dir, account, r.N, m.Target) {
			outbound.FeedbackQuestion(s.dir, account, r.N, "")
		}
		delivery.NoteOnboardingUse(s.dir, account, outbound.UsedFeature(r))
		if err := s.q.Append(s.dir, r); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: queue:", err)
			lost = true
		} else {
			if delivery.IsTextOrder(m, r) {
				// Only an order that really reached the queue is recorded, so a relay can later
				// prove the user sent it to this session.
				if err := delivery.RecordOrder(s.dir, r, time.Now()); err != nil {
					fmt.Fprintln(os.Stderr, "walkie: order record:", err)
				}
			}
			// Nobody reads a paused session's queue until resume, so the user would wait
			// in silence. Only the user's own orders get the answer.
			if r.Kind == "ORDER" && claimPauseNotice(filepath.Join(s.dir, "sessions", strconv.Itoa(r.N))) {
				paused = true
			}
			// A session that is not paused can still have no reader. The order waits two
			// minutes, then the user hears about it once.
			s.watchForReader(r, m.Chat)
		}
	}
	return wakes, news, lost, paused
}

// pauseNoticeText is what a paused session answers to the user's order, once per pause.
const pauseNoticeText = "This session is paused. Your message is kept; send /resume to wake it."

// pauseToldFile remembers which pause of a session the user was told about.
const pauseToldFile = "pause-told"

// claimPauseNotice says whether the session in folder d is paused and its user was not told yet
// in this pause, and notes that they are told now. A pause is known by its mark and the mark's
// time, so after any resume and a new pause the notice comes back, whatever command did it.
func claimPauseNotice(d string) bool {
	key := queue.PauseKey(d)
	if key == "" || strings.TrimSpace(statedir.SessionFile(d, pauseToldFile)) == key {
		return false
	}
	if err := statedir.WriteFile(filepath.Join(d, pauseToldFile), key+"\n"); err != nil {
		// Without the note every order would get the notice again, so none goes out.
		fmt.Fprintln(os.Stderr, "walkie: pause notice:", err)
		return false
	}
	return true
}

// tellPaused answers in the chat an order came from that its session is paused. It goes out
// the way any send does, so it must not run under s.mu.
func (s *server) tellPaused(chat string) {
	if r := s.handle(wire.Request{Cmd: "send", To: chat, Text: pauseNoticeText}); !r.OK {
		fmt.Fprintln(os.Stderr, "walkie: could not say a session is paused:", r.Error)
	}
}

// tellNotQueued answers in the group an order came from when it never reached the queue, since
// WhatsApp shows it as delivered. It goes out the way any send does, so it must not run under
// s.mu.
func (s *server) tellNotQueued(group string) {
	if r := s.handle(wire.Request{Cmd: "send", To: group, Text: "Not queued, send it again."}); !r.OK {
		fmt.Fprintln(os.Stderr, "walkie: could not say an order was not queued:", r.Error)
	}
}

// tellNotKept says "send it again" in a session's group when the groups file cannot be read.
// The usual send path needs that file, so this sends straight to WhatsApp, with a slot.
func (s *server) tellNotKept(group string) {
	s.mu.Lock()
	now := time.Now()
	if now.Sub(s.notKeptAt[group]) < time.Minute {
		s.mu.Unlock()
		return
	}
	ok, why := s.takeSlot(now, group)
	if ok {
		if s.notKeptAt == nil {
			s.notKeptAt = map[string]time.Time{}
		}
		s.notKeptAt[group] = now
	}
	s.mu.Unlock()
	if !ok {
		fmt.Fprintln(os.Stderr, "walkie: no slot to say a message was not kept:", why)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
	defer cancel()
	if _, err := s.wa.SendText(ctx, group, "Not queued, send it again."); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: could not say a message was not kept:", err)
	}
}

// closeIntake stops new requests: it closes the quit channel and the listener. Every exit
// starts with it.
func (s *server) closeIntake() {
	s.quitOnce.Do(func() { close(s.quit) })
	if ln := s.listener.Load(); ln != nil {
		(*ln).Close()
	}
}

// serve answers requests until the socket fails; the error makes the daemon exit non-zero,
// so launchd starts it again. A quit request ends it with nil instead, so the daemon exits 0
// and launchd leaves it stopped.
func (s *server) serve(ln net.Listener) error {
	// An exit that came before serve started finds no listener to close, so it is closed here.
	s.listener.Store(&ln)
	select {
	case <-s.quit:
		ln.Close()
		return nil
	default:
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-s.quit:
				return nil
			default:
			}
			return err
		}
		go func() {
			defer conn.Close()
			var r wire.Request
			dec := json.NewDecoder(bufio.NewReader(conn))
			if err := dec.Decode(&r); err != nil {
				json.NewEncoder(conn).Encode(daemonapi.Fail("bad request"))
				return
			}
			// quit is answered before the server's lock is taken: a daemon busy with a long send
			// must still be able to stop. The answer goes out first, then the socket closes.
			if r.Cmd == "quit" {
				json.NewEncoder(conn).Encode(daemonapi.Response{OK: true})
				s.offAsked.Store(true)
				s.closeIntake()
				return
			}
			// wait and peek run outside the server's lock and its deadline: a session that
			// waits for hours must never hold up a send.
			if queue.IsQueueCmd(r.Cmd) {
				s.serveQueue(conn, dec, r)
				return
			}
			// A permission prompt waits for minutes, so it runs outside them too.
			if r.Cmd == "permwait" {
				s.servePermWait(conn, dec, r)
				return
			}
			// A peer request is judged by who really sent it, so the daemon asks the kernel.
			// An agent's send writes its board line only when it comes from that session's harness.
			if r.Cmd == "peersend" || r.Cmd == "codexexit" || r.Cmd == "codexreset" || r.Cmd == "send" || r.Cmd == "boardturn" || r.Cmd == "turnend" {
				r.CallerPID = platform.ConnPeerPID(conn)
			}
			s.answerThenWork(conn, s.handle(r))
		}()
	}
}

// statusParts are the parts a session saves about what it is doing.
var statusParts = []string{"mark", "task", "repo"}

// setStatus stores the parts it is given. Only the first call with a body or a repo part
// pins a message.
func (s *server) setStatus(ctx context.Context, r wire.Request, set map[string]bool) daemonapi.Response {
	n, err := strconv.Atoi(r.To)
	if err != nil || n < 1 || n > 99 || strconv.Itoa(n) != r.To {
		return daemonapi.Fail("status needs a session number from 1 to 99")
	}
	if len(r.Parts) == 0 {
		return daemonapi.Fail("status needs a part: mark, task or repo")
	}
	for k, v := range r.Parts {
		if !slices.Contains(statusParts, k) {
			return daemonapi.Fail("status: unknown part " + k)
		}
		// The pin banner shows one line only, so a part with a break would hide the rest.
		if strings.ContainsFunc(v, unicode.IsControl) || strings.ContainsAny(v, "\u2028\u2029") {
			return daemonapi.Fail("status: " + k + " must be one line")
		}
	}
	// A caller may send the whole pinned message, which is the only way a multi-line pin gets
	// made: parts stay one line each. The body may hold line breaks and no other control rune.
	if strings.ContainsFunc(r.Pin, func(c rune) bool { return unicode.IsControl(c) && c != '\n' }) ||
		strings.ContainsAny(r.Pin, "\u2028\u2029") {
		return daemonapi.Fail("status: pin must be text with line breaks only")
	}
	d := filepath.Join(s.dir, "sessions", r.To)
	group, err := os.ReadFile(filepath.Join(d, "group"))
	jid := strings.TrimSpace(string(group))
	if err != nil || !set[jid] || parkedNow(s.dir)[jid] {
		return daemonapi.Fail("status needs this session's owned group")
	}
	for k, v := range r.Parts {
		if err := os.WriteFile(filepath.Join(d, "status-"+k), []byte(v), 0600); err != nil {
			return daemonapi.Fail("status: cannot save " + k + ": " + err.Error())
		}
	}
	// The pin goes up once, with the body the caller composed. Any edit or new pin pulls the
	// phone chat up or leaves a "deleted" mark, so later changes stay in the files and the group
	// name.
	pin := r.Pin
	if pin == "" {
		// A caller that sends no body keeps the old shape: the repo part plus the fixed help.
		pin = shortIntro(r.Parts["repo"])
		if pin == "" {
			return daemonapi.Response{OK: true}
		}
	}
	if old, _ := os.ReadFile(filepath.Join(d, "status-id")); len(old) > 0 {
		return daemonapi.Response{OK: true}
	}
	now := time.Now()
	if s.othersWait(now, jid) || !s.limit.Free(now, jid) {
		return s.queuePin(jid, r.To, pin, now)
	}
	s.takeSlot(now, jid)
	return chatgroups.PinStatus(ctx, s.wa, d, jid, pin)
}

// queuePin puts a session's intro pin in the outbox. A session gets one pin, so a pin already
// waiting for this group is the answer and no second one queues.
func (s *server) queuePin(jid, session, body string, now time.Time) daemonapi.Response {
	queued := daemonapi.Response{OK: true, Status: "queued"}
	items, err := s.out.Items(jid)
	if err != nil {
		return daemonapi.Fail("NOT SENT: cannot read the outbox: " + brief.Line(err.Error()))
	}
	for _, it := range items {
		if it.Kind == delivery.OutboxPin {
			return queued
		}
	}
	req := wire.Request{Cmd: "pin", To: jid, Pin: body, Parts: map[string]string{"session": session}}
	if _, err := s.out.Add(delivery.OutboxItem{ID: s.wa.NewID(), Kind: delivery.OutboxPin, Req: req, Queued: now}); errors.Is(err, delivery.ErrQueueFull) {
		return daemonapi.Fail("NOT SENT: queue full")
	} else if err != nil {
		return daemonapi.Fail("NOT SENT: cannot queue: " + brief.Line(err.Error()))
	}
	s.wakeOutbox()
	return queued
}

// shortIntro is the pin a caller gets when it sends no body: the repo plus the fixed help. No
// repo gives no pin.
func shortIntro(repo string) string {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return ""
	}
	return repo + "\n\nReply in this group to give instructions.\nSend ? to check status."
}
