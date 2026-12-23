package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/outbound"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

func TestOnboardingAnswerGoesToAnnouncementOnly(t *testing.T) {
	s, wa, dir, w := adoptRig(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "workspace"), w.ID)
	w.Groups = []string{g}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	wa.subGroups = map[string][]string{w.Community: {w.Announcement}}
	wa.facts = map[string]wsops.GroupFacts{w.Announcement: {Parent: w.Community, Default: true}}
	if err := recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "work"}}); err != nil {
		t.Fatal(err)
	}
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "finished", Parts: map[string]string{"progress": "move", "close": "done"}})
	if !r.OK {
		t.Fatal(r.Error)
	}
	if r.AfterAnswer != nil {
		r.AfterAnswer()
	}
	if len(wa.sent) != 2 || !strings.HasPrefix(wa.sent[1], "text "+w.Announcement+" ") {
		t.Fatalf("want answer then separate Announcement tip: %q", wa.sent)
	}
	if len(s.limit.Sent) != 2 {
		t.Fatalf("answer and tip used %d slots", len(s.limit.Sent))
	}
	if !strings.Contains(wa.sent[1], "Give your agent a task") {
		t.Fatalf("no quick start: %q", wa.sent)
	}
}

func TestOnboardingCLILocalizedAnswer(t *testing.T) {
	s, wa, dir, w := adoptRig(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "workspace"), w.ID)
	w.Groups = []string{g}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	wa.subGroups = map[string][]string{w.Community: {w.Announcement}}
	wa.facts = map[string]wsops.GroupFacts{w.Announcement: {Parent: w.Community, Default: true}}
	serveTest(t, s, dir)
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "kerjakan ini"}})
	code, out, errOut := runTestCLI(t, dir, "send", "1", "--done", "--tip", "quick-start", "--tip-language", "id", "--tip-text", "Kirim tugas ke grup session. Pin menunjukkan repo.", "Selesai.")
	if code != 0 {
		t.Fatalf("exit %d %q %q", code, out, errOut)
	}
	if len(wa.sent) != 2 || !strings.Contains(wa.sent[1], w.Announcement+" Kirim tugas") {
		t.Fatalf("localized tip missing: %q", wa.sent)
	}
}

func TestOnboardingCLIContextIsReadOnly(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	serveTest(t, s, dir)
	code, out, errOut := runTestCLI(t, dir, "onboarding", "1")
	if code != 0 || !strings.Contains(out, "quick-start") {
		t.Fatalf("context: exit %d %q %q", code, out, errOut)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("lookup sent: %q", wa.sent)
	}
	if _, err := os.Stat(filepath.Join(dir, "onboarding")); !os.IsNotExist(err) {
		t.Fatalf("lookup wrote state: %v", err)
	}
}

func onboardingRig(t *testing.T, simple bool) (*server, *fakeWA, string, workspaces.Workspace, string) {
	t.Helper()
	s, wa, dir, w := adoptRig(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	w.Groups = []string{g}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	if simple {
		if err := clienv.SaveGroups(s.dir, map[string]bool{g: true}, w.Community); err != nil {
			t.Fatal(err)
		}
	} else {
		statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "workspace"), w.ID)
	}
	wa.subGroups = map[string][]string{w.Community: {w.Announcement}}
	wa.facts = map[string]wsops.GroupFacts{w.Announcement: {Parent: w.Community, Default: true}}
	if err := recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "work"}}); err != nil {
		t.Fatal(err)
	}
	return s, wa, dir, w, g
}

func TestOnboardingSimpleAnnouncementDoesNotEnableCommands(t *testing.T) {
	s, wa, dir, w, g := onboardingRig(t, true)
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "done", Parts: map[string]string{"progress": "move", "close": "done"}})
	if !r.OK || r.AfterAnswer == nil {
		t.Fatalf("no callback: %+v", r)
	}
	r.AfterAnswer()
	if len(wa.sent) != 2 || !strings.HasPrefix(wa.sent[1], "text "+w.Announcement+" ") {
		t.Fatalf("Simple routing: %q", wa.sent)
	}
	if got := s.handle(wire.Request{Cmd: "send", To: w.Announcement, Text: "arbitrary"}); got.OK {
		t.Fatal("tip delivery allowlisted an unbound Announcement")
	}
	s.onMessage(wire.InMsg{Chat: w.Announcement, ID: "UNBOUND", Text: "do something"})
	if got := readQueue(t, dir, 1); len(got) != 0 {
		t.Fatalf("unbound Announcement executed: %+v", got)
	}
}

func TestOnboardingInvalidCandidateDoesNotLoseAnswer(t *testing.T) {
	for _, parts := range []map[string]string{
		{"tip": "unknown"},
		{"tip": "quick-start", "tip-language": "../../id", "tip-text": "hello"},
		{"tip": "quick-start", "tip-text": strings.Repeat("a", wire.MaxText+1)},
	} {
		s, wa, _, _, g := onboardingRig(t, false)
		parts["progress"] = "move"
		parts["close"] = "done"
		r := s.handle(wire.Request{Cmd: "send", To: g, Text: "answer", Parts: parts})
		if !r.OK {
			t.Fatal("bad tip lost the answer: " + r.Error)
		}
		if r.AfterAnswer != nil {
			r.AfterAnswer()
		}
		if len(wa.sent) != 1 {
			t.Fatalf("invalid tip sent: %q", wa.sent)
		}
	}
}

func TestOnboardingSkipsAreConsumedWithoutRetry(t *testing.T) {
	for _, name := range []string{"missing", "wrong parent", "not default", "ambiguous", "directory error", "full limit", "waiting queue", "known failure", "uncertain", "changed binding"} {
		t.Run(name, func(t *testing.T) {
			s, wa, dir, w, g := onboardingRig(t, false)
			r := s.handle(wire.Request{Cmd: "send", To: g, Text: "answer", Parts: map[string]string{"progress": "move", "close": "done"}})
			if !r.OK || r.AfterAnswer == nil {
				t.Fatalf("main answer %+v", r)
			}
			expected := 1
			switch name {
			case "missing":
				wa.subGroups = map[string][]string{}
			case "wrong parent":
				wa.facts[w.Announcement] = wsops.GroupFacts{Parent: "other", Default: true}
			case "not default":
				wa.facts[w.Announcement] = wsops.GroupFacts{Parent: w.Community}
			case "ambiguous":
				wa.subGroups[w.Community] = append(wa.subGroups[w.Community], "120363000000000093@g.us")
				wa.facts["120363000000000093@g.us"] = wsops.GroupFacts{Parent: w.Community, Default: true}
			case "directory error":
				wa.subErr = errors.New("unreadable")
			case "full limit":
				s.limit = delivery.NewLimiter(1, 20, 60)
				s.limit.Allow(time.Now(), g)
			case "waiting queue":
				waitIn(t, s, w.Announcement, "WAIT", "older message", time.Now())
			case "known failure":
				wa.sendErr = errors.New("refused")
				expected = 2
			case "uncertain":
				wa.sendErr = context.DeadlineExceeded
				expected = 2
			case "changed binding":
				statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "group"), "120363000000000099@g.us")
			}
			r.AfterAnswer()
			if len(wa.sent) != expected {
				t.Fatalf("unexpected sends %q", wa.sent)
			}
			if got := s.out.Count(w.Announcement); got != 0 && name != "waiting queue" {
				t.Fatalf("tip queued: %d", got)
			}
			if name == "waiting queue" {
				items, err := s.out.Items(w.Announcement)
				if err != nil || len(items) != 1 {
					t.Fatalf("queue changed: %v %v", items, err)
				}
				if err := s.out.Remove(items[0]); err != nil {
					t.Fatal(err)
				}
			}
			// Replaying the completed exchange cannot revive its opportunity.
			wa.sendErr = nil
			wa.subErr = nil
			s.limit = delivery.NewLimiter(60, 20, 60)
			recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "another task"}})
			next := s.handle(wire.Request{Cmd: "send", To: g, Text: "next", Parts: map[string]string{"progress": "move", "close": "done"}})
			if next.AfterAnswer != nil {
				next.AfterAnswer()
			}
			if name == "changed binding" {
				// The old group belongs to no session any more, so the replay cannot revive the
				// opportunity its skip consumed: its own answer goes, no tip follows.
				if len(wa.sent) != expected+1 || strings.Contains(strings.Join(wa.sent, "\n"), w.Announcement) {
					t.Fatalf("changed binding revived a tip: %q", wa.sent)
				}
				return
			}
			if len(wa.sent) != expected+1 {
				t.Fatalf("tip retried: %q", wa.sent)
			}
		})
	}
}

func TestOnboardingOnlyConfirmedUserExchangesQualify(t *testing.T) {
	for _, name := range []string{"no request", "reaction", "progress", "start", "known answer failure", "uncertain answer"} {
		t.Run(name, func(t *testing.T) {
			s, wa, dir, _, g := onboardingRig(t, false)
			parts := map[string]string{"progress": "move", "close": "done"}
			switch name {
			case "no request":
				os.Remove(orderbook.OrdersPath(s.dir, 1))
			case "reaction":
				os.Remove(orderbook.OrdersPath(s.dir, 1))
				recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "REACTION", ID: "R1", Target: "A1"}})
			case "progress":
				delete(parts, "close")
			case "start":
				delete(parts, "close")
				parts["start"] = "1"
			case "known answer failure":
				wa.sendErr = errors.New("refused")
			case "uncertain answer":
				wa.sendErr = context.DeadlineExceeded
			}
			r := s.handle(wire.Request{Cmd: "send", To: g, Text: "text", Parts: parts})
			if r.AfterAnswer != nil {
				r.AfterAnswer()
			}
			user, _ := wa.Self()
			if _, err := os.Stat(delivery.OnboardingPath(dir, user)); !os.IsNotExist(err) {
				t.Fatalf("non-exchange consumed budget: %v", err)
			}
		})
	}
}

// The agent may not have read an order whose delivery is unsure. Closing it is not a proven
// exchange, so the answer goes out alone and no tip is reserved.
func TestOnboardingUnreadOrderEarnsNoTip(t *testing.T) {
	s, wa, dir, _, g := onboardingRig(t, false)
	putDelivery(t, dir, 1, "O1", delivery.AdmissionUncertain)
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "finished", Parts: map[string]string{"progress": "move", "close": "done"}})
	if !r.OK {
		t.Fatal(r.Error)
	}
	if r.AfterAnswer != nil {
		r.AfterAnswer()
	}
	if len(wa.sent) != 1 {
		t.Fatalf("want the answer only, got %q", wa.sent)
	}
	user, _ := wa.Self()
	if _, err := os.Stat(delivery.OnboardingPath(dir, user)); !os.IsNotExist(err) {
		t.Fatalf("an unread order reserved a tip: %v", err)
	}
}

func TestOnboardingContextRejectsCorruptBudget(t *testing.T) {
	s, wa, dir, _, _ := onboardingRig(t, false)
	user, _ := wa.Self()
	path := delivery.OnboardingPath(dir, user)
	os.MkdirAll(filepath.Dir(path), 0700)
	os.WriteFile(path, []byte("null"), 0600)
	if r := s.handle(wire.Request{Cmd: "onboarding", To: "1"}); r.OK {
		t.Fatalf("corrupt budget advertised tips: %+v", r)
	}
}

func TestOnboardingQueuedAnswerQualifiesOnlyOnDelivery(t *testing.T) {
	s, wa, dir, w, g := onboardingRig(t, false)
	s.limit = delivery.NewLimiter(1, 20, 60)
	s.limit.Allow(time.Now(), g)
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "answer", Parts: map[string]string{"progress": "move", "close": "done"}})
	if !r.OK || r.Status != "queued" {
		t.Fatalf("not queued: %+v", r)
	}
	user, _ := wa.Self()
	if _, err := os.Stat(delivery.OnboardingPath(dir, user)); !os.IsNotExist(err) {
		t.Fatalf("queued receipt qualified: %v", err)
	}
	s.limit = delivery.NewLimiter(60, 20, 60)
	it, _, _, _ := s.pickNext(time.Now())
	if it == nil {
		t.Fatal("no queued answer")
	}
	if after := s.sendPicked(*it, nil, "", time.Now()); after != nil {
		after()
	}
	if len(wa.sent) != 2 || !strings.HasPrefix(wa.sent[1], "text "+w.Announcement+" ") {
		t.Fatalf("queued answer did not qualify: %q", wa.sent)
	}
}

func TestOnboardingVoiceReadinessDoesNotAskPermission(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("native speech helper is macOS only")
	}
	s, _, _, _, _ := onboardingRig(t, false)
	old := platform.Media
	t.Cleanup(func() { platform.Media = old })
	platform.Media.LookPath = func(string) (string, error) { return "/tools/ffmpeg", nil }
	platform.Media.Helper = func(string) (string, error) { return "/tools/speech", nil }
	status := "authorized"
	platform.Media.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "/tools/speech" || len(args) != 1 || args[0] != "--authorization-status" {
			t.Fatalf("unexpected readiness command %s %q", name, args)
		}
		return []byte(status), nil
	}
	account, _ := s.wa.Self()
	if !outbound.OnboardingCaps(s.dir, account, 1, "voice").Voice {
		t.Fatal("authorized working native path omitted")
	}
	status = "denied"
	if outbound.OnboardingCaps(s.dir, account, 1, "voice").Voice {
		t.Fatal("denied path offered voice")
	}
}

// A feature the user already used is never offered back, and the routed item is where that
// use is visible: a STATUS never becomes an order, and orderbook.QuoteText strips a media tag.
func TestOnboardingFeatureUseHidesTheTips(t *testing.T) {
	for _, tc := range []struct {
		name    string
		msg     wire.InMsg
		tip     string
		control string
		harness string // set where a copy answers, so the message never becomes a routed item
	}{
		{"status", wire.InMsg{Kind: "message", Text: "?"}, "status", "photo", ""},
		{"status from a copy", wire.InMsg{Kind: "message", Text: "?"}, "status", "photo", "Claude Code"},
		{"photo", wire.InMsg{Kind: "message", Text: "look", Image: func(context.Context) ([]byte, error) { return nil, nil }}, "photo", "status", ""},
		{"voice", wire.InMsg{Kind: "message", Voice: func(context.Context) ([]byte, error) { return nil, nil }}, "voice", "status", ""},
		{"document", wire.InMsg{Kind: "message", Text: "read it", Attachment: &wire.Attachment{Kind: "document", Name: "report.pdf"}}, "document", "status", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir, _, g := onboardingRig(t, false)
			if tc.name == "voice" {
				// Without a transcriber the voice tip is ineligible anyway, so the use would
				// prove nothing.
				statedir.WriteFile(filepath.Join(dir, "transcriber"), "say-it\n")
			}
			if tc.harness != "" {
				statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "harness"), tc.harness+"\n")
				s.background = func(f func()) { f() }
			}
			// A binding on another group, so this session's group is still unspent and the
			// lookup really lists the catalog.
			user, _ := s.wa.Self()
			if _, err := delivery.ReserveOnboarding(context.Background(), dir, user, "120363000000000002@g.us", true, "", delivery.OnboardingContext{Used: map[string]bool{}}); err != nil {
				t.Fatal(err)
			}
			m := tc.msg
			m.ID, m.Chat, m.Time = "USE-"+tc.name, g, time.Now().Unix()
			s.onMessage(m)
			if tc.harness != "" && len(readQueue(t, dir, 1)) != 0 {
				t.Fatal("the agent got the \"?\", so no copy was asked")
			}
			r := s.handle(wire.Request{Cmd: "onboarding", To: "1"})
			if !r.OK {
				t.Fatal(r.Error)
			}
			if !strings.Contains(r.Parts["context"], `"`+tc.control+`"`) {
				t.Fatalf("no candidates to hide: %s", r.Parts["context"])
			}
			if strings.Contains(r.Parts["context"], `"`+tc.tip+`"`) {
				t.Fatalf("a used feature was offered back: %s", r.Parts["context"])
			}
		})
	}
}

// A configured transcriber makes voice work on any OS, so the voice tip stays available.
func TestOnboardingVoiceTipWithAConfiguredTranscriber(t *testing.T) {
	s, _, dir, _, _ := onboardingRig(t, false)
	statedir.WriteFile(filepath.Join(dir, "transcriber"), "say-it\n")
	account, _ := s.wa.Self()
	if !outbound.OnboardingCaps(dir, account, 1, "voice").Voice {
		t.Fatal("a configured transcriber was not seen as ready")
	}
}

// The budget keys on the group, so a reused session number on a new group is another binding.
func TestOnboardingReusedNumberOnANewGroup(t *testing.T) {
	s, wa, dir, w, g := onboardingRig(t, false)
	user, _ := wa.Self()
	first := s.handle(wire.Request{Cmd: "send", To: g, Text: "answer", Parts: map[string]string{"progress": "move", "close": "done"}})
	if !first.OK || first.AfterAnswer == nil {
		t.Fatalf("first binding %+v", first)
	}
	first.AfterAnswer()
	g2 := makeGroup(t, s, "@2")
	statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "group"), g2)
	w.Groups = append(w.Groups, g2)
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "work"}})
	second := s.handle(wire.Request{Cmd: "send", To: g2, Text: "answer", Parts: map[string]string{"progress": "move", "close": "done"}})
	if !second.OK {
		t.Fatalf("the second answer: %+v", second)
	}
	if second.AfterAnswer != nil {
		second.AfterAnswer()
	}
	st, err := delivery.ReadOnboarding(delivery.OnboardingPath(dir, user))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Bindings) != 2 || st.Bindings[0] != g || st.Bindings[1] != g2 {
		t.Fatalf("bindings %v, want %q and %q", st.Bindings, g, g2)
	}
}

// The Announcement lookup is a slow WhatsApp read: it must not hold the daemon lock, or every
// other request waits behind a tip.
func TestOnboardingLookupLeavesTheLockFree(t *testing.T) {
	s, wa, _, w, g := onboardingRig(t, false)
	entered, release := make(chan struct{}), make(chan struct{})
	wa.onSubGroups = func(string) {
		close(entered)
		<-release
	}
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "answer", Parts: map[string]string{"progress": "move", "close": "done"}})
	if !r.OK || r.AfterAnswer == nil {
		t.Fatalf("main answer %+v", r)
	}
	done := make(chan struct{})
	go func() { r.AfterAnswer(); close(done) }()
	<-entered
	// The lookup is held now. A status request must be answered without waiting for it.
	answered := make(chan struct{})
	go func() {
		s.handle(wire.Request{Cmd: "status"})
		close(answered)
	}()
	select {
	case <-answered:
	case <-time.After(2 * time.Second):
		t.Fatal("a status request waited behind the onboarding lookup")
	}
	close(release)
	<-done
	// The held lookup still ends in the same verified Announcement.
	wa.mu.Lock()
	sent := slices.Clone(wa.sent)
	wa.mu.Unlock()
	if len(sent) != 2 || !strings.HasPrefix(sent[1], "text "+w.Announcement+" ") {
		t.Fatalf("the tip after the lookup %q, want the Announcement", sent)
	}
}

// A workspace marked removing while the lookup runs gets no tip: the locked check still holds.
func TestOnboardingRemovingDuringTheLookupSendsNothing(t *testing.T) {
	s, wa, dir, w, g := onboardingRig(t, false)
	wa.onSubGroups = func(string) {
		removing := w
		removing.Removing = true
		if err := workspaces.SaveIn(dir, removing); err != nil {
			t.Fatal(err)
		}
	}
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "answer", Parts: map[string]string{"progress": "move", "close": "done"}})
	r.AfterAnswer()
	if len(wa.sent) != 1 {
		t.Fatalf("a removing workspace got a tip: %q", wa.sent)
	}
}

// A Simple session whose saved community changed while the lookup runs gets no tip.
func TestOnboardingSimpleCommunityChangeDuringTheLookupSendsNothing(t *testing.T) {
	s, wa, _, _, g := onboardingRig(t, true)
	wa.onSubGroups = func(string) {
		if err := clienv.SaveGroups(s.dir, map[string]bool{g: true}, "120363000000000077@g.us"); err != nil {
			t.Fatal(err)
		}
	}
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "answer", Parts: map[string]string{"progress": "move", "close": "done"}})
	r.AfterAnswer()
	if len(wa.sent) != 1 {
		t.Fatalf("a changed Simple community got a tip: %q", wa.sent)
	}
}

// A lookup that uses most of its deadline still leaves the send its own time.
func TestOnboardingSlowLookupStillLeavesTheSendItsTime(t *testing.T) {
	s, wa, _, w, g := onboardingRig(t, false)
	old := onboardingLookupTimeout
	onboardingLookupTimeout = 50 * time.Millisecond
	t.Cleanup(func() { onboardingLookupTimeout = old })
	wa.onSubGroups = func(string) { time.Sleep(45 * time.Millisecond) }
	wa.onSend = func(string) { time.Sleep(20 * time.Millisecond) }
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "answer", Parts: map[string]string{"progress": "move", "close": "done"}})
	r.AfterAnswer()
	if len(wa.sent) != 2 || !strings.HasPrefix(wa.sent[1], "text "+w.Announcement+" ") {
		t.Fatalf("a slow lookup starved the send: %q", wa.sent)
	}
}

// A workspace whose recorded Announcement moved during the lookup gets no tip.
func TestOnboardingAnnouncementMoveDuringTheLookupSendsNothing(t *testing.T) {
	s, wa, dir, w, g := onboardingRig(t, false)
	wa.onSubGroups = func(string) {
		moved := w
		moved.Announcement = "120363000000000088@g.us"
		if err := workspaces.SaveIn(dir, moved); err != nil {
			t.Fatal(err)
		}
	}
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "answer", Parts: map[string]string{"progress": "move", "close": "done"}})
	r.AfterAnswer()
	if len(wa.sent) != 1 {
		t.Fatalf("a moved Announcement got a tip: %q", wa.sent)
	}
}

// A Simple session whose own group left the set during the lookup gets no tip.
func TestOnboardingSimpleGroupLeftDuringTheLookupSendsNothing(t *testing.T) {
	s, wa, _, _, g := onboardingRig(t, true)
	wa.onSubGroups = func(string) {
		if err := clienv.SaveGroups(s.dir, map[string]bool{}, ""); err != nil {
			t.Fatal(err)
		}
	}
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "answer", Parts: map[string]string{"progress": "move", "close": "done"}})
	r.AfterAnswer()
	if len(wa.sent) != 1 {
		t.Fatalf("a group that left the set got a tip: %q", wa.sent)
	}
}

func TestOnboardingAnnouncementExchangeConsumesFirstOpportunity(t *testing.T) {
	s, wa, dir, w, group := onboardingRig(t, false)
	if err := orderbook.WriteOrders(s.dir, 1, nil); err != nil {
		t.Fatal(err)
	}
	if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "role"), "dispatcher"); err != nil {
		t.Fatal(err)
	}
	if err := bindDispatcher(dir, w.ID, 1); err != nil {
		t.Fatal(err)
	}
	answer := func() {
		t.Helper()
		r := s.handle(wire.Request{Cmd: "send", To: group, Text: "done", Parts: map[string]string{"progress": "move", "close": "done"}})
		if !r.OK {
			t.Fatal(r.Error)
		}
		if r.AfterAnswer != nil {
			r.AfterAnswer()
		}
	}
	s.onMessage(wire.InMsg{Chat: w.Announcement, ID: "ANN-FIRST", Text: "plan the week"})
	if r := s.handle(delivered("1", "ANN-FIRST")); !r.OK {
		t.Fatal(r.Error)
	}
	putDelivery(t, dir, 1, "ANN-FIRST", delivery.AdmissionConfirmed)
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].ID != "ANN-FIRST" || open[0].Chat != w.Announcement {
		t.Fatalf("Announcement order was not delivered: %+v", open)
	}
	answer()
	user, _ := wa.Self()
	state, err := delivery.ReadOnboarding(delivery.OnboardingPath(dir, user))
	if err != nil || !slices.Equal(state.Bindings, []string{group}) {
		t.Fatalf("confirmed Announcement exchange did not consume its opportunity: %+v %v", state, err)
	}
	if len(wa.sent) != 2 || !strings.HasPrefix(wa.sent[0], "text "+group+" ") || !strings.HasPrefix(wa.sent[1], "text "+w.Announcement+" ") {
		t.Fatalf("want answer in session group and quick start in Announcement: %q", wa.sent)
	}
	s.onMessage(wire.InMsg{Chat: group, ID: "GROUP-LATER", Text: "another task"})
	if r := s.handle(delivered("1", "GROUP-LATER")); !r.OK {
		t.Fatal(r.Error)
	}
	answer()
	if len(wa.sent) != 3 || !strings.HasPrefix(wa.sent[2], "text "+group+" ") {
		t.Fatalf("later task produced a delayed or duplicate tip: %q", wa.sent)
	}
}

// The workers tip talks about a dispatcher, so a session in a workspace made with none is
// marked and the tip is left out for it.
func TestOnboardingCapsMarkAWorkspaceWithNoDispatcher(t *testing.T) {
	for _, tc := range []struct {
		dispatcher string
		none       bool
	}{{"Codex", false}, {"", false}, {statedir.NoDispatcher, true}} {
		t.Run("dispatcher "+brief.OrUnknown(tc.dispatcher), func(t *testing.T) {
			s, _, dir, w, _ := onboardingRig(t, false)
			if _, err := workspaces.Update(dir, w.ID, func(cur *workspaces.Workspace) { cur.Dispatcher = tc.dispatcher }); err != nil {
				t.Fatal(err)
			}
			account, _ := s.wa.Self()
			caps := outbound.OnboardingCaps(dir, account, 1, "")
			if !caps.ByProject || caps.NoDispatcher != tc.none {
				t.Fatalf("caps %+v", caps)
			}
			if got := delivery.OnboardingEligible("workers", caps); got == tc.none {
				t.Fatalf("workers tip eligible=%v for dispatcher %q", got, tc.dispatcher)
			}
		})
	}
}
