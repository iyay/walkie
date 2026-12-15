package app

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/lifecycle"
	"walkie/internal/phonestart"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// takeoverWords reads the words of a /takeover, lower case. A forward, media or a swipe-reply
// is never the command, the same as every other daemon word.
func takeoverWords(m wire.InMsg) ([]string, bool) {
	if m.Forwarded || m.Image != nil || m.Voice != nil || m.Attachment != nil || m.Quoted != "" {
		return nil, false
	}
	words := strings.Fields(strings.ToLower(m.Text))
	if len(words) == 0 || words[0] != "/takeover" {
		return nil, false
	}
	return words, true
}

// catchTakeover reads /takeover in a session group of a workspace or in its Announcement. Every
// check that can refuse runs here, before anything launches, and the chat hears one line.
func (s *server) catchTakeover(m wire.InMsg, st delivery.SessionState) bool {
	words, ok := takeoverWords(m)
	if !ok {
		return false
	}
	s.mu.Lock()
	echo, announcement, here := lifecycle.WordPlace(st, m)
	s.mu.Unlock()
	if echo {
		return false
	}
	reply := func(text string) {
		s.background(func() { s.groupNote(m.Chat, "*walkie:* "+text) })
	}
	w, ok := phonestart.StartWorkspace(s.dir, m.Chat, announcement, here)
	if !ok {
		reply("/takeover works only in a session group or the Announcement of a workspace.")
		return true
	}
	n, rest, why := takeoverTarget(words[1:], announcement, here)
	if why != "" {
		reply(why)
		return true
	}
	if why := s.takeoverRefusal(w, n); why != "" {
		reply(why)
		return true
	}
	// The launch words follow the /start rules, so a word walkie cannot use gets its list.
	c, tuning, refusal, _ := phonestart.StartChoice(s.dir, w, append([]string{"/takeover"}, rest...))
	if refusal != "" {
		reply(refusal)
		return true
	}
	live, why := wsops.OwnerRefusal(s.dir, &s.orders, n)
	if why != "" {
		reply(why)
		return true
	}
	if why := takeoverLaunchable(s.dir, c.Harness); why != "" {
		reply(why)
		return true
	}
	token, err := wsops.NewLaunchToken()
	if err != nil {
		reply("cannot make a takeover claim: " + brief.Line(err.Error()))
		return true
	}
	claim := wsops.TakeoverClaim{
		Token:     token,
		Session:   n,
		HarnessID: strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(s.dir, n), "harness-id")),
		Harness:   c.Harness,
		Terminal:  c.Terminal,
		Model:     tuning.Model,
		Effort:    tuning.Effort,
		MadeAt:    time.Now(),
	}
	if err := wsops.SaveTakeoverClaim(s.dir, claim); err != nil {
		reply("cannot save the takeover: " + brief.Line(err.Error()))
		return true
	}
	// The takeover counts as running at once, so a second /takeover is refused, but its clock
	// starts only at the launch: a slow handoff must not eat the new agent's time.
	s.takeovers.Register(n, claim.Token)
	reply(fmt.Sprintf("Taking over #%d with %s in %s.", n, c.Harness, c.Terminal))
	s.background(func() {
		if live == harnessrt.OwnerAlive && !wsops.AskHandoff(s.dir, n, claim.Token) {
			s.groupNote(m.Chat, fmt.Sprintf("*walkie:* #%d: no handoff in time, so the new agent reads the old transcript instead.", n))
		}
		s.startTakeoverClock(m.Chat, claim)
		if err := wsops.LaunchTakeover(s.dir, w, claim); err != nil {
			s.takeovers.End(n, claim.Token)
			s.groupNote(m.Chat, "*walkie:* the takeover of #"+fmt.Sprint(n)+" did not launch: "+brief.Line(err.Error()))
		}
	})
	return true
}

// startTakeoverClock starts the clock of the takeover that runs on claim. When it runs out
// first, the takeover ends, so its claim gets no stop any more, and the chat it was asked in
// hears it did not finish.
func (s *server) startTakeoverClock(chat string, claim wsops.TakeoverClaim) {
	s.takeovers.StartClock(claim, func() {
		s.groupNote(chat, fmt.Sprintf("*walkie:* #%d: takeover did not finish, so the old agent stays as it was.", claim.Session))
	})
}

// takeoverDone is the daemon request a takeover start sends once the session moved, so the
// clock stops and the group can be told.
func (s *server) takeoverDone(r wire.Request) daemonapi.Response {
	n, ok := statedir.ParseSession(r.Parts["session"])
	if !ok {
		return daemonapi.Fail("takeoverdone needs a session")
	}
	if !s.takeovers.End(n, r.Parts["token"]) {
		return daemonapi.Fail(fmt.Sprintf("no takeover of #%d waits on that claim", n))
	}
	// The asked effort comes from the request and ends up in the group, so only a known effort
	// word is kept. Any other value is dropped.
	asked := r.Parts["asked"]
	if !slices.Contains(harnesskit.EffortWords, asked) {
		asked = ""
	}
	// The pin and the notice are sends of their own, which take the lock this request holds,
	// so they run once it is let go.
	return daemonapi.Response{After: func() daemonapi.Response {
		s.finishTakeover(n, asked)
		return daemonapi.Response{OK: true}
	}}
}

// codingAgentPrefix is the pin line that names the harness of a plain session.
const codingAgentPrefix = "- *Coding Agent:* "

// takeoverPin is a saved pin text with the new agent's harness and model. A worker pin has no
// harness line, so only its model changes. The old model would be a wrong claim, so even an
// unknown one replaces it.
func takeoverPin(saved, harness, model string) string {
	if model == "" {
		model = "unknown"
	}
	body := queue.WithLine(saved, codingAgentPrefix, harness)
	return queue.WithModelOnly(queue.WithLine(body, queue.ModelPrefix, model))
}

// takeoverNotice is the line that tells a group its takeover is done. It names the model only
// when walkie knows it. It says what the user asked for only when the model ends in another
// effort word: with no effort word there, walkie cannot tell what runs, so it claims no mismatch.
func takeoverNotice(n int, harness, model, asked string) string {
	text := fmt.Sprintf("*walkie:* Session #%d taken over by %s", n, harness)
	model = brief.Line(model)
	if model == "" || model == "unknown" {
		return text + "."
	}
	text += " · " + model
	parts := strings.Split(model, " · ")
	runs := strings.ToLower(strings.TrimSpace(parts[len(parts)-1]))
	if asked != "" && asked != runs && slices.Contains(harnesskit.EffortWords, runs) {
		text += " (asked " + asked + ")"
	}
	return text + "."
}

// finishTakeover shows the new agent in session n's group: the intro pinned again with its
// harness and model, one line that the takeover is done, and for a dispatcher its harness on
// the workspace record. asked is the effort the user asked for, or empty. The chat is never
// cleared. Each failure only goes to the log.
func (s *server) finishTakeover(n int, asked string) {
	d := statedir.SessionDir(s.dir, n)
	group := strings.TrimSpace(statedir.SessionFile(d, "group"))
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	if group == "" {
		return
	}
	if statedir.IsDispatcherRole(d) {
		// A dispatcher's group is the shared Announcement, which pins nothing of its own.
		if id := strings.TrimSpace(statedir.SessionFile(d, workspaces.File)); id != "" {
			if _, err := workspaces.Update(s.dir, id, func(cur *workspaces.Workspace) {
				if cur.DispatcherSession == n {
					cur.Dispatcher = harness
				}
			}); err != nil {
				fmt.Fprintln(os.Stderr, "walkie: takeover: dispatcher record:", err)
			}
		}
	} else if saved := statedir.SessionFile(d, "pin-text"); strings.TrimSpace(saved) != "" {
		body := takeoverPin(saved, harness, strings.TrimSpace(statedir.SessionFile(d, "model")))
		ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
		s.mu.Lock()
		now := time.Now()
		if s.othersWait(now, group) || !s.limit.Free(now, group) {
			if r := s.queuePin(group, strconv.Itoa(n), body, now); !r.OK {
				fmt.Fprintln(os.Stderr, "walkie: takeover pin:", r.Error)
			}
		} else {
			s.takeSlot(now, group)
			if r := chatgroups.PinStatus(ctx, s.wa, d, group, body); !r.OK {
				fmt.Fprintln(os.Stderr, "walkie: takeover pin:", r.Error)
			}
		}
		s.mu.Unlock()
		cancel()
	}
	if r := s.handle(wire.Request{Cmd: "send", To: group, Text: takeoverNotice(n, harness, statedir.SessionFile(d, "model"), asked)}); !r.OK {
		fmt.Fprintln(os.Stderr, "walkie: takeover notice:", r.Error)
	}
}

// takeoverLaunchable refuses a harness whose launch cannot carry the takeover. OpenCode starts
// walkie from its plugin with a fixed set of keys, and a launch.json command may end in no
// walkie start at all.
func takeoverLaunchable(dir, harness string) string {
	cfg, err := launcher.LaunchCommands(dir)
	if err != nil {
		return "cannot read the launch commands: " + brief.Line(err.Error())
	}
	argv, ok := cfg.Command(harness)
	if !ok || harness == "OpenCode" || !strings.HasSuffix(argv[len(argv)-1], "walkie start") {
		return phonestart.WordFor(harness) + " cannot take over a session yet: its launch does not end in walkie start."
	}
	return ""
}

// takeoverTarget finds the session a /takeover names: #N first, else the session of the group
// it was typed in. The Announcement belongs to no session, so there #N is required.
func takeoverTarget(words []string, announcement bool, here int) (int, []string, string) {
	if len(words) > 0 && strings.HasPrefix(words[0], "#") {
		n, ok := statedir.ParseSession(strings.TrimPrefix(words[0], "#"))
		if !ok {
			return 0, nil, fmt.Sprintf("%s is not a session number.", words[0])
		}
		return n, words[1:], ""
	}
	if announcement || here == 0 {
		return 0, nil, "name the session to take over, like /takeover #2 claude tmux."
	}
	return here, words, ""
}

// takeoverRefusal says why session n cannot be taken over from workspace w, before its agent
// is even looked at: it must exist, belong to w, and have no takeover running.
func (s *server) takeoverRefusal(w workspaces.Workspace, n int) string {
	d := statedir.SessionDir(s.dir, n)
	if strings.TrimSpace(statedir.SessionFile(d, "group")) == "" {
		return fmt.Sprintf("there is no session #%d.", n)
	}
	if strings.TrimSpace(statedir.SessionFile(d, workspaces.File)) != w.ID {
		return fmt.Sprintf("session #%d is not in this workspace.", n)
	}
	if s.takeovers.Running(n) {
		return fmt.Sprintf("a takeover of #%d already runs.", n)
	}
	return ""
}
