// Package cmdline is the walkie command line: it reads one command, runs it, and talks to the
// daemon over its socket. It stands below the daemon package and never imports it, so the
// root main.go hands the daemon in through DaemonMain.
package cmdline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"walkie/internal/buildinfo"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/installer"
	"walkie/internal/lifecycle"
	"walkie/internal/outbound"
	"walkie/internal/peers"
	"walkie/internal/permission"
	"walkie/internal/platform"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
	"walkie/internal/watching"
	"walkie/internal/wire"
	"walkie/internal/wsops"
)

// DaemonMain runs the daemon. The daemon package stands above this one, so the root main.go
// sets it before RunCLI. A variable, so a CLI test can prove the entry point without linking
// to WhatsApp.
var DaemonMain func(dir, phone string) error

// UsageText is the help: what a person types, grouped by job, then what works from the phone.
// Hook commands are left out, since only the hooks run them.
const UsageText = `usage: walkie <command> [args]

Get started
  install [--custom] [--bundle <archive>]
                                    set up walkie step by step, or change a setting;
                                    --custom asks about every option
  link [<phone> [--accept-risk]]    link WhatsApp; it shows the risk and asks first
  alert [off]                       set up phone alerts through ntfy, or stop them
  status                            whether the daemon runs, and for which account
  doctor [<n>] [--push]             what is wrong and its fix; --push sends a test
  version                           print the walkie version
  help                              print this text

Sessions
  start [--harness <name>] [--harness-id <id>] [--model <model>] [--new] [label]
                                    start a session here and print its number.
                                    It takes back this tab's stopped session;
                                    when it cannot pick one, they show under
                                    REUSE AVAILABLE and it exits 3; --new skips
                                    both
      --dispatcher <harness>        By project: the agent that coordinates it
      --replace-dispatcher <n>      replace dispatcher session n, after a yes
      --launch <group>/<token>      bind a native app's new conversation to its group
      --replace-app                 make this app the workspace's app for this harness
  up [start flags] [--stream | --no-watch]
                                    start or resume, with exactly one watcher
  ls                                list every session that holds a number
  board <n> [--doing "<line>" | --idle]
                                    what n's workspace says it does, or set your line
  stop <n|all>                      pause one session's watcher, or every one
  resume [<n>] [--detach] [--offer <offer>] [--harness <name> --harness-id <id>]
                                    wake a paused watcher, or take a stopped one over
  resume all                        after a restart, reopen every session here
  attach <n> --group <name>         move session n into an existing workspace group
  close <n|all>                     end a session, or every one, for good; the harness
                                    keeps running
  exit [<n>] [--harness OpenCode --harness-id <id>]
                                    close the session, then end its harness. Codex:
                                    pending exit, see exit --status <operation-id>
                                    OpenCode: walkie_exit, then Ctrl+C
  prune [all] [--yes]               list the sessions that can never run again
      --yes                         remove them; all --yes removes every session

Projects (By project)
  workspace status                  this folder's community, dispatcher and workers
  workspace init --dispatcher <harness> [--backend <name>]
                                    record the workspace and start its agents.
                                    A backend is herdr, herdr-app, tmux, terminal,
                                    rex or ghostty
  workspace dispatcher <harness>    give a workspace with no dispatcher one
  workspace backend <name>          move this folder's workspace to another terminal
  workspace remove [--workspace <id>] [--yes]
                                    list this folder's workspace; --yes removes it
  agent start <n> [harness]         start one more worker for dispatcher session n
  agent stop <n>                    stop one managed agent; walkie stop only pauses
  agent stop --launch <workspace> <token>
                                    forget a worker with no terminal

Settings
  sleep on|off|status               keep the computer awake while a session is watched
  sleep lid on|off|status           Mac: stay awake with the lid closed
  login on|off|status|plan          start walkie at login; plan shows what is written
  notification <n> on|off|status    allow or block one session's phone pushes
  review <n> on|off|status          allow or block one session's review documents
  shell [on|off]                    let !<command> in a WhatsApp group run in a shell
  server <url> [token] | off        your own ntfy server for pushes, or ntfy.sh again
  telemetry on|off|status           anonymous daily usage counts, or what is sent
  feedback status                   your /feedback deliveries and their state
  feedback retry <id>               send one failed feedback again
  feedback configure --endpoint <https-url> < token-file
                                    point feedback at another collector

In WhatsApp
  a message in a session group      reaches that session's agent only
  ?                                 a one-line status of the session
  /stop                             pause the session's watcher
  /resume                           wake a paused session
  /new                              a fresh conversation, where the harness takes it
  /context                          Claude Code: how full the agent's context is
  /compact [instructions]           Claude Code: compact once the agent is idle
  /hold, /send, /cancel             gather messages, then send them or drop them
  /feedback <text>                  send your thoughts to the walkie team
  /help                             every word that works in that group
  attach #<n>                       in a phone group that waits: move session n in
  photo, voice note, file           reach the agent; a voice note arrives as text
  forward                           reference material, never an order
  emoji or swipe-reply              answer a question; a thumbs up is a yes
  swipe-reply allow or deny         answer a permission prompt; no emoji does;
                                    in the Announcement type allow <code> or deny <code>
  a new group in a community        starts an agent: name it codex herdr, claude app
  the Announcement                  By project: talk to the dispatcher

For agents
  send <n> "<text>" ["<push text>"]
                                    send to the session's group
      --start | --done | --ask | --blocker
                                    work began, final answer, a question, or stuck
      --notify | --notify-emergency
                                    also push; emergency pushes even with them off
      --doc <file> | --image <file>
                                    send a file or a picture
      --review <file>               send a spec or plan; a .md goes as a phone PDF
      --tip <id> [--tip-language <tag> --tip-text "<text>"]
                                    attach one onboarding tip
      --feedback-invite [--feedback-language <tag> --feedback-text <text>]
                                    invite feedback with a final answer
  say <n> [send flags] "<text>"     send if on WhatsApp, else print it and say why
  peer <from> <to> [--fyi] "<text>"
                                    one message to another session in the workspace;
                                    --fyi is news that wakes nobody
  peer <from> <to> --order <id> ["<note>"]
                                    hand on one of the user's orders
  onboarding <n>                    read-only tip context for the first answer
  settle <n>                        close open reactions that need no answer
  replies <n> [show|accepted|retry <id>] | <n> accepted --all
                                    inspect and resolve handoff attempts
  reroute <item-id> --offer <offer-id> --to <n>
                                    hand a held reply to another live session
  reroute list                      every held reply with its state and offer
  watch <n> [--once|--detach]       hand queued replies to the session's harness
  transcribe <voice note>           print the text of one saved voice note
  pane-state <n>                    whether the session's pane reads idle; types nothing

Maintenance
  daemon [state] [phone] | on | off | status
                                    run the daemon, or switch it on or off
  update [--version <x.y.z>] [--bundle <archive>] [--rollback]
                                    replace walkie, keeping the old version on disk
  recover [--backup <archive>] [--dir <state>]
                                    restore a migrated install from its backup
  migrate [--from <dir>] [--backup <dir>]
                                    back up an old walkie install, then take it over
  group-create status|resolve <attempt> --group <jid>|--not-created
                                    inspect or resolve an uncertain group creation

Every setting with its state and the command that changes it: run walkie install again.
`

// HelpColumn is where every description in UsageText starts.
const HelpColumn = 36

// helpCommand finds the command part of a help line: the words before the description
// column. A wrapped description line starts at the column, so it has none.
var helpCommand = regexp.MustCompile(`^( {2}| {6})(\S.*?)(  +\S.*)?$`)

// HelpFor gives the help as a terminal should show it. With color on, section titles are
// bold and command names take the accent, so the eye finds a command fast. The codes go
// around the words only, so the columns stay where UsageText puts them.
func HelpFor(color bool) string {
	if !color {
		return UsageText
	}
	lines := strings.Split(UsageText, "\n")
	for i, line := range lines {
		switch {
		case line == "" || strings.HasPrefix(line, "usage:") || strings.HasPrefix(line, "Every setting"):
		case !strings.HasPrefix(line, " "):
			lines[i] = "\x1b[" + installer.SgrBold + "m" + line + "\x1b[0m"
		default:
			if m := helpCommand.FindStringSubmatch(line); m != nil {
				lines[i] = m[1] + "\x1b[" + installer.SgrAccent + "m" + m[2] + "\x1b[0m" + m[3]
			}
		}
	}
	return strings.Join(lines, "\n")
}

// CLI is one run of the application: the state folder it works on and where its words go.
type CLI struct{ clienv.Env }

// RunCLI is the whole application: it resolves the one state folder, then runs one command.
func RunCLI(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(errOut, UsageText)
		return 2
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(out, HelpFor(installer.WantColor(out, os.Getenv("NO_COLOR"))))
		return 0
	}
	if args[0] == "version" {
		fmt.Fprintln(out, "walkie "+buildinfo.Version)
		return 0
	}
	// A harness hook must never fail the harness, so harness-event reports the problem
	// on stderr and still exits 0.
	failCode := 2
	if args[0] == "harness-event" {
		failCode = 0
	}
	// A command that names its own state folder is not stopped by an ambiguous one.
	dir := ""
	if len(args) >= 2 && (args[0] == "serve" || (args[0] == "daemon" && !upkeep.IsDaemonSwitchWord(args[1]))) && args[1] != "" {
		dir = args[1]
	} else {
		resolved, err := statedir.Resolve(os.Executable)
		if err != nil {
			fmt.Fprintln(errOut, "walkie:", err)
			return failCode
		}
		dir = resolved
	}
	// Before any command can make the state folder: a restore that a crash cut short is
	// finished first, or the command would start over with an empty one.
	note, err := upkeep.FinishCutRestore(dir)
	if err != nil {
		fmt.Fprintln(errOut, "walkie:", err)
		return failCode
	}
	if note != "" {
		fmt.Fprintln(errOut, note)
	}
	c := &CLI{Env: clienv.Env{Dir: dir, In: in, Out: out, Err: errOut}}
	return c.runCounted(ctx, args)
}

// CommandContext gives a command the context it runs under. Only watch, start and up get one
// that Ctrl-C or SIGTERM cancels, so they can clean up. Every other command keeps the
// default signal handling, so a prompt such as install still dies on Ctrl-C.
func CommandContext(ctx context.Context, name string) (context.Context, context.CancelFunc) {
	if name != "watch" && name != "start" && name != "up" {
		return ctx, func() {}
	}
	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	// Once the first signal lands, give the signals back to the system. A second Ctrl-C
	// then kills a command that is stuck while it cleans up.
	context.AfterFunc(sigCtx, stop)
	return sigCtx, stop
}

// newCLI is one run of the application for a state folder, with no output of its own.
func newCLI(dir string) *CLI { return &CLI{Env: clienv.Env{Dir: dir}} }

// Run sends one command to its handler. A command that does not exist is a mistake, never
// text to deliver somewhere.
func (c *CLI) Run(ctx context.Context, args []string) int {
	ctx, stop := CommandContext(ctx, args[0])
	defer stop()
	switch args[0] {
	case "daemon":
		return c.daemon(args[1:])
	case "serve":
		// The old launchd plist runs "<binary> serve <state> <phone>", so that spelling keeps
		// starting a daemon after the rename.
		if len(args) != 3 {
			fmt.Fprint(c.Err, UsageText)
			return 2
		}
		return c.runDaemon(args[1:])
	case "status":
		return c.status()
	case "start":
		return lifecycle.Start(&c.Env, ctx, args[1:])
	case "resume":
		return lifecycle.Resume(&c.Env, ctx, args[1:])
	case "attach":
		return chatgroups.Attach(&c.Env, args[1:])
	case "up":
		return upkeep.Up(&c.Env, ctx, args[1:])
	case "pane-state":
		return queue.PaneState(&c.Env, ctx, args[1:])
	case "workspace":
		return wsops.WorkspaceCommand(&c.Env, ctx, args[1:])
	case "ls":
		return lifecycle.List(&c.Env)
	case "stop":
		return lifecycle.Stop(&c.Env, args[1:])
	case "prune":
		return lifecycle.Prune(&c.Env, ctx, args[1:])
	case "close":
		return lifecycle.Close(&c.Env, ctx, args[1:])
	case "feedback":
		return outbound.FeedbackCommand(&c.Env, ctx, args[1:])
	case "telemetry":
		return outbound.TelemetryCommand(&c.Env, args[1:])
	case "onboarding":
		return outbound.Onboarding(&c.Env, ctx, args[1:])
	case "send":
		return outbound.Send(&c.Env, ctx, args[1:])
	case "say":
		return outbound.Say(&c.Env, ctx, args[1:])
	case "agent":
		return lifecycle.AgentCommand(&c.Env, ctx, args[1:])
	case "peer":
		return peers.PeerCommand(&c.Env, ctx, args[1:])
	case "settle":
		return outbound.Settle(&c.Env, args[1:])
	case "notification":
		return outbound.Notification(&c.Env, args[1:])
	case "review":
		return outbound.Review(&c.Env, args[1:])
	case "shell":
		return upkeep.ShellSwitch(&c.Env, args[1:])
	case "server":
		return outbound.Server(&c.Env, args[1:])
	case "link":
		return installer.Link(&c.Env, ctx, args[1:])
	case "alert":
		return installer.Alert(&c.Env, args[1:])
	case "setup":
		return installer.Setup(&c.Env, ctx, args[1:])
	case "sleep":
		return upkeep.Sleep(&c.Env, args[1:])
	case "login":
		return upkeep.Login(&c.Env, args[1:])
	case "group-create":
		return chatgroups.GroupCreate(&c.Env, args[1:])
	case "migrate":
		return upkeep.MigrateCommand(&c.Env, args[1:])
	case "install":
		return c.install(ctx, args[1:])
	case "update":
		return upkeep.UpdateCommand(&c.Env, ctx, args[1:])
	case "integrations":
		return c.integrations(args[1:])
	case "recover":
		return upkeep.RecoverCommand(&c.Env, args[1:])
	case "transcribe":
		return upkeep.Transcribe(&c.Env, args[1:])
	case "reroute":
		return outbound.Reroute(&c.Env, args[1:])
	case "replies":
		return outbound.Replies(&c.Env, args[1:])
	case "doctor":
		return upkeep.Doctor(&c.Env, args[1:])
	case "board":
		return peers.Board(&c.Env, args[1:])
	case "watch":
		return watching.Watch(&c.Env, ctx, args[1:])
	case "exit":
		return lifecycle.Exit(&c.Env, ctx, args[1:])
	case "ask-guard":
		return lifecycle.AskGuard(&c.Env, c.In)
	case "permission-guard":
		return permission.PermissionGuard(&c.Env, ctx, c.In)
	case "watch-guard":
		return watching.WatchGuard(&c.Env, c.In)
	case "skill-seen":
		return lifecycle.SkillSeen(&c.Env, c.In)
	case "resume-hint":
		return watching.ResumeHint(&c.Env, c.In)
	case "new-session":
		return watching.NewSession(&c.Env, c.In)
	case "channel-hint":
		return watching.ChannelHint(&c.Env, c.In)
	case "watch-target":
		return watching.WatchTarget(&c.Env, args[1:])
	case "harness-event":
		return harnessrt.HarnessEvent(&c.Env, c.In, args[1:])
	}
	fmt.Fprint(c.Err, UsageText)
	return 2
}

// daemon runs the daemon for this state folder. The account number comes from setup when the
// caller does not name it.
func (c *CLI) daemon(args []string) int {
	// The exact words on, off and status in the first place are the switch, never a folder.
	if len(args) > 0 && upkeep.IsDaemonSwitchWord(args[0]) {
		if len(args) != 1 {
			fmt.Fprint(c.Err, UsageText)
			return 2
		}
		return upkeep.DaemonSwitch(&c.Env, args[0])
	}
	return c.runDaemon(args)
}

// runDaemon runs the daemon for the folder and account the arguments name.
func (c *CLI) runDaemon(args []string) int {
	dir := c.Dir
	if len(args) > 0 && args[0] != "" {
		dir = args[0]
	}
	// The daemon is off on purpose. Exit 0, or the login agent would start it again at once.
	if st, off := platform.ReadOffMark(dir); off {
		if st.Reason == "" {
			fmt.Fprintln(c.Err, "walkie: daemon is off (meow-off is set), not starting")
		} else {
			fmt.Fprintln(c.Err, "walkie: not starting: "+st.Line(time.Now()))
		}
		return 0
	}
	phone := ""
	if len(args) > 1 {
		phone = args[1]
	}
	if phone == "" {
		data, err := os.ReadFile(filepath.Join(dir, "self"))
		if err != nil {
			fmt.Fprintf(c.Err, "walkie: run /walkie setup <phone> first: no account number in %s\n", dir)
			return 2
		}
		phone = strings.TrimSpace(string(data))
	}
	if DaemonMain == nil {
		fmt.Fprintln(c.Err, "walkie: this build has no daemon to start")
		return 1
	}
	if err := DaemonMain(dir, phone); err != nil {
		fmt.Fprintln(c.Err, "walkie:", err)
		// Another daemon already serves this folder, so nothing is wrong. Exit 0 so the login
		// agent leaves this one stopped instead of retrying forever.
		if errors.Is(err, platform.ErrAnotherDaemon) {
			return 0
		}
		return 1
	}
	return 0
}

// status says whether a daemon answers, and which account it serves.
func (c *CLI) status() int {
	resp, err := c.Ask(wire.Request{Cmd: "status"})
	if err != nil {
		// A daemon that turned itself off says why, so the user knows the next step.
		if st, off := platform.ReadOffMark(c.Dir); off && st.Reason != "" {
			fmt.Fprintln(c.Out, "walkie daemon: not running ("+st.Line(time.Now())+")")
			return 1
		}
		fmt.Fprintln(c.Out, "walkie daemon: not running")
		return 1
	}
	fmt.Fprintln(c.Out, "walkie daemon: "+resp.Status)
	if resp.Status != "linked" {
		return 1
	}
	return 0
}
