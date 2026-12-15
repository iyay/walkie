package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/phonestart"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// A group the user makes on the phone inside a workspace community gets an agent. It waits as a
// pending group until the harness and the terminal are known. The record lives on disk, so a
// daemon restart keeps the wait.

// onJoinedGroup takes a group only when every check says the user made it for walkie. Any other
// group of the account is none of walkie's business, so it is dropped without a word.
func (s *server) onJoinedGroup(j chatgroups.PhoneGroup) {
	s.countPhoneCreate(j)
	if j.Type != "new" || j.Default || j.Parent == "" || !whatsapp.GroupIDPattern.MatchString(j.ID) || !chatgroups.MadeByUser(s.wa, j.Senders) {
		return
	}
	if p, ok := s.takeGroup(j); ok {
		s.background(func() { s.startPendingGroup(p, j.Topic) })
	}
}

// countPhoneCreate counts a group the account itself just made, wherever it was made: a group
// made on the phone spends the same WhatsApp limit as one walkie makes, even outside any
// community. It runs before the filter of onJoinedGroup, so a group walkie does not take still
// counts. The default subgroup comes with its community, which is already one create. walkie's
// own create fires this event too, and the id check in CountCreate keeps it at one.
func (s *server) countPhoneCreate(j chatgroups.PhoneGroup) {
	if j.Type != "new" || j.Default || !whatsapp.GroupIDPattern.MatchString(j.ID) || !chatgroups.MadeByUser(s.wa, j.Senders) {
		return
	}
	// The same lock as a create, so two writes of the count never lose one another.
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ours() {
		return
	}
	if err := chatgroups.NewCreationStore(s.dir, s.phone).CountCreate(j.ID); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: the group create count could not be saved:", brief.Line(err.Error()))
		return
	}
	// The phone is where the warning matters most, so the workspace of its community hears it.
	if w, ok := chatgroups.WorkspaceOfCommunity(s.dir, j.Parent); ok && j.Parent != "" {
		s.noticeBudgetLow(w.ID)
	}
}

func (s *server) takeGroup(j chatgroups.PhoneGroup) (chatgroups.PendingGroup, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ours() {
		return chatgroups.PendingGroup{}, false
	}
	w, ok := chatgroups.WorkspaceOfCommunity(s.dir, j.Parent)
	if !ok {
		return chatgroups.PendingGroup{}, false
	}
	// The user has no reply channel for a group walkie did not take, so the refusal is logged.
	if w.Removing {
		fmt.Fprintln(os.Stderr, "walkie: left new group alone:", workspaces.ErrRemoving(w.ID), j.ID)
		return chatgroups.PendingGroup{}, false
	}
	set, community, err := clienv.GroupsIn(s.dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: cannot read state/groups:", err)
		return chatgroups.PendingGroup{}, false
	}
	if set[j.ID] {
		return chatgroups.PendingGroup{}, false
	}
	// walkie's own create fires this same event and can beat its record. An open attempt means
	// the group may be that one, and an unreadable guard cannot say it is not.
	guard, err := chatgroups.NewCreationStore(s.dir, s.phone).Load()
	if err != nil || guard.Attempt != "" {
		fmt.Fprintln(os.Stderr, "walkie: left new group alone, a group create is open or the guard cannot be read:", j.ID)
		return chatgroups.PendingGroup{}, false
	}
	p := chatgroups.PendingGroup{Group: j.ID, Workspace: w.ID}
	if err := chatgroups.SavePendingGroup(s.dir, p); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: pending group:", err)
		return chatgroups.PendingGroup{}, false
	}
	set[j.ID] = true
	if err := clienv.SaveGroups(s.dir, set, community); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: cannot save state/groups:", err)
		chatgroups.DropPendingGroup(s.dir, j.ID)
		return chatgroups.PendingGroup{}, false
	}
	if _, err := workspaces.Update(s.dir, w.ID, func(cur *workspaces.Workspace) {
		if !slices.Contains(cur.Groups, j.ID) {
			cur.Groups = append(slices.Clone(cur.Groups), j.ID)
		}
	}); err != nil {
		// With no entry on the workspace the router could never reach this group, so it is
		// not taken at all.
		fmt.Fprintln(os.Stderr, "walkie: cannot record the group on its workspace:", err)
		delete(set, j.ID)
		if err := clienv.SaveGroups(s.dir, set, community); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: cannot save state/groups:", err)
		}
		if err := chatgroups.DropPendingGroup(s.dir, j.ID); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: pending group:", err)
		}
		return chatgroups.PendingGroup{}, false
	}
	return p, true
}

// launchPendingGroup runs in the background, since a launch can take seconds and the event worker
// must keep moving.
func (s *server) launchPendingGroup(p chatgroups.PendingGroup, c phonestart.GroupChoice) {
	go s.runPendingLaunch(p, c)
}

// runPendingLaunch starts the agent of a claimed group. A launch that surely started nothing lets
// the user answer again. One that may have started something is never tried again, since that
// could leave two agents in one group.
func (s *server) runPendingLaunch(p chatgroups.PendingGroup, c phonestart.GroupChoice) {
	err := s.startGroupAgent(p, c)
	switch {
	case err == nil:
	case launcher.ErrorsIsUncertain(err):
		if s.updateClaim(p, func(cur *chatgroups.PendingGroup) { cur.Dead = true }) {
			where := "its terminal"
			if c.Terminal == harnesskit.NativeTerminal {
				where = "the " + c.Harness + " app"
			}
			s.groupNote(p.Group, "The agent may or may not have started, so walkie will not try again. Check "+where+": "+brief.Line(err.Error()))
		}
	default:
		if s.updateClaim(p, func(cur *chatgroups.PendingGroup) { cur.Launch = "" }) {
			s.groupNote(p.Group, "The agent did not start: "+brief.Line(err.Error())+"\nReply to try again.")
		}
	}
}

// updateClaim changes a record only while it still holds this claim. The agent may have bound the
// group while its launch was still answering, and that record must stay gone.
func (s *server) updateClaim(p chatgroups.PendingGroup, change func(*chatgroups.PendingGroup)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := chatgroups.LoadPendingGroup(s.dir, p.Group)
	if err != nil || cur.Launch != p.Launch {
		return false
	}
	change(&cur)
	if err := chatgroups.SavePendingGroup(s.dir, cur); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: pending group:", err)
		return false
	}
	return true
}

// nativeOwner is the owner check a native launch proves its source with. A var, so a test can
// stand in for a running app session.
var nativeOwner = func(state string) func(int) harnessrt.OwnerLive {
	return harnessrt.RecoveryOwner(&clienv.Env{Dir: state})
}

func (s *server) startGroupAgent(p chatgroups.PendingGroup, c phonestart.GroupChoice) error {
	// An app group never opens a terminal: its own launcher makes the conversation in the app.
	if c.Terminal == harnesskit.NativeTerminal {
		ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout+harnessrt.CodexBootstrapTimeout)
		defer cancel()
		if c.Harness == "Codex" {
			return s.launchNativeCodex(ctx, p, nativeOwner(s.dir))
		}
		return s.launchNativeClaude(p, nativeOwner(s.dir))
	}
	unlock, err := wsops.LockWorkspaceLaunch(context.Background(), s.dir, p.Workspace)
	if err != nil {
		return err
	}
	defer unlock()
	// The wait for the lock can outlast the grace, so the claim is checked here, and the grace
	// counts from now.
	if !s.updateClaim(p, func(cur *chatgroups.PendingGroup) { cur.ClaimedAt = time.Now() }) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
	defer cancel()
	w, err := workspaces.LoadIn(s.dir, p.Workspace)
	if err != nil {
		return err
	}
	if _, err := os.Stat(w.Root); err != nil {
		return fmt.Errorf("the project folder is not there: %w", err)
	}
	if !clienv.FreeSessionNumber(s.dir) {
		return fmt.Errorf("all %d session numbers are taken", statedir.MaxSession)
	}
	cfg, err := launcher.LaunchCommands(s.dir)
	if err != nil {
		return err
	}
	argv, why := harnesskit.TunedCommand(cfg, c.Harness, c.Terminal, harnesskit.LaunchTuning{Model: p.Model, Effort: p.Effort})
	if why != "" {
		return errors.New(why)
	}
	cfg.Commands[c.Harness] = argv
	backend, err := terminals.BackendFor(c.Terminal, terminals.RealTermRun)
	if err != nil {
		return err
	}
	place, err := chatgroups.GroupLaunchPlace(ctx, s.dir, w, backend, c.Terminal)
	if err != nil {
		return err
	}
	spec, err := launcher.AgentSpec(cfg, c.Harness, w.Root, w.ID, "worker", p.Launch)
	if err != nil {
		return err
	}
	spec.Env["WALKIE_GROUP"] = p.Group
	session, err := launcher.PrepareOpencode(ctx, s.dir, cfg, c.Harness, &spec)
	if err != nil {
		return err
	}
	if _, _, err := wsops.LaunchWorkerSpec(ctx, s.dir, w, backend, place, spec, c.Harness, p.Launch); err != nil {
		return err
	}
	if session != "" {
		// The tab is up, so a failed command is told to the group instead of failing the launch.
		launcher.SendOpencodeLaunch(s.dir, session, spec, func(err error) {
			// A send can fail after the agent bound, and that agent must not be told to close.
			if cur, loadErr := chatgroups.LoadPendingGroup(s.dir, p.Group); loadErr != nil || cur.Launch != p.Launch {
				return
			}
			s.groupNote(p.Group, "The agent started, but walkie may not have started in it: "+brief.Line(err.Error())+
				"\nRun opencode service restart once, close that tab, wait 3 minutes, then reply here to try again.")
		})
	}
	return nil
}

// adoptName is the old session group name. validAdoptName takes it or a session word, so this
// request can rename nothing else.
var adoptName = regexp.MustCompile(`^Session [0-9]{1,2}$`)

// adoptNumberName is a new session group name, the number and the word, like "#9 lyra". The
// word is checked against the list on its own.
var adoptNumberName = regexp.MustCompile(`^#[0-9]{1,2} ([a-z]+)$`)

// adoptWordName is the group name a CLI from before the number moved to the front sends, the
// word and the number, like "lyra • 9".
var adoptWordName = regexp.MustCompile(`^([a-z]+) • [0-9]{1,2}$`)

// validAdoptName says whether a phone group may take this name: Session <n>, a session word,
// the number and a session word, or a session word and its number. The older forms still pass,
// so a CLI from before each change can still adopt.
func validAdoptName(name string) bool {
	if adoptName.MatchString(name) || slices.Contains(chatgroups.SessionWords, name) {
		return true
	}
	if m := adoptNumberName.FindStringSubmatch(name); m != nil {
		return slices.Contains(chatgroups.SessionWords, m[1])
	}
	m := adoptWordName.FindStringSubmatch(name)
	return m != nil && slices.Contains(chatgroups.SessionWords, m[1])
}

// adoptGroup gives a group the user made its session name, once, when its agent binds: the
// session's word and number, or Session <n> for a session with no word. The record goes first,
// so a replay renames nothing. A failed rename leaves the name the group has.
func (s *server) adoptGroup(ctx context.Context, r wire.Request) daemonapi.Response {
	if !validAdoptName(r.Name) {
		return daemonapi.Fail("not a session group name")
	}
	p, err := chatgroups.LoadPendingGroup(s.dir, r.To)
	if err != nil || p.Dead || p.Launch == "" || p.Launch != r.Parts["launch"] {
		return daemonapi.Fail("not a group waiting for this agent")
	}
	if err := chatgroups.DropPendingGroup(s.dir, r.To); err != nil {
		return daemonapi.Fail(brief.Line(err.Error()))
	}
	if err := s.wa.Rename(ctx, r.To, r.Name); err != nil {
		return daemonapi.Fail("group keeps its name: " + brief.Line(err.Error()))
	}
	if p.From != "" {
		// The chat where /start was typed waits for the session name. The send takes s.mu,
		// so it runs once this request lets it go.
		name := r.Name
		return daemonapi.Response{OK: true, After: func() daemonapi.Response {
			s.background(func() { s.groupNote(p.From, "New session "+name+" is up in its own group.") })
			return daemonapi.Response{OK: true}
		}}
	}
	return daemonapi.Response{OK: true}
}
