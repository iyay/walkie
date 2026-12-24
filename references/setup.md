# Setup and settings

Read only for install, setup, settings, or optional notification and machine integration commands. Normal starts need only the core and current harness reference. `walkie install` and `walkie update` require the user to ask for them.


## The walkie command

Everything below runs the installed `walkie` binary: `walkie start`, `walkie send`, `walkie watch` and the rest. When the harness shell does not have it on `PATH`, call it as `~/.local/bin/walkie`. Its state lives in `~/.local/state/walkie` (or the folder `WALKIE_STATE` names); below, `<state>` means that folder. `walkie help` lists the commands. Claude Code loads its skill from `~/.claude/skills/walkie`. Codex, omp, pi and OpenCode share one skill in `~/.agents/skills/walkie`; it is a regular file, not a link to the Claude Code copy. Codex hooks stay under `~/.codex/hooks`.

`walkie install` runs a short wizard: which coding agents, whether to link a WhatsApp number now, and a review. The link prompt reads `Link a number now? Type y to link, Enter to skip:`; only a typed `y` or `yes` links a number, and a machine with a saved link is not asked. The review's `Apply? [Y/n]` is the yes for the install and for every settings file its `hooks` row counts; a changed file keeps a backup. A first install takes these without asking: By project with no dispatcher (turn one on with `walkie workspace dispatcher <harness>`), no tmux check, the lid hold unchanged, keep awake on, phone alerts later (`walkie alert` or `/walkie topic <name>`), and no Speech Recognition prompt. A later run keeps the saved layout, dispatcher, alerts and sleep settings. It ends with at most three next steps. `walkie install --custom` asks everything, and the rest of this paragraph describes it.

The custom wizard checks the computer, then explains four steps: coding agents, WhatsApp connection, phone alerts via ntfy, and review/apply. Choices with more than yes or no are numbered; the number, the old word, or Enter for the default all work. It asks nothing about sleep, login or voice: a first install turns sleep prevention on, a re-run keeps every setting as it is, and the review shows each with its state and the `walkie sleep` or `walkie login` command that changes it. On a Mac with the lid hold off and keep awake on, it asks after the layout "Keep agents running with the lid closed? (recommended) [Y/n]": Enter or `y` turns the hold on after the review the way `walkie sleep lid on` does, so sudo asks for the password once; `n` runs nothing; any other answer asks again. A failed sudo does not fail the install: the `lid closed` row shows the reason and the next steps name `walkie sleep lid on`. The review also prints one `voice notes` row: ready, ready with the user's own transcriber (its command is never shown), ffmpeg missing, or not available on this platform. On a Mac with ffmpeg and no own transcriber, install asks macOS for Speech Recognition once after apply, only when it was never answered. The numbered next steps at the end list only what is left to do, voice included only when ffmpeg is missing or Speech Recognition is off. After the coding agents it says Walkie works best with agents inside Herdr, Rex or tmux, shows a `terminals` row of what this computer has (the review repeats it), and the next steps ask to install one when none of the three is found. Then it asks how to organise sessions: Simple (the default, and what a machine installed before this has) puts every session group in one "Walkie" community; By project gives each Git repository its own community and asks "Use a dispatcher? (recommended) [Y/n]" after explaining it: one agent in the project's Announcement channel that you talk to instead of each group. Enter or `y` asks which of the chosen harnesses dispatches and checks for tmux, offering `brew install tmux` or the `apt-get`, `dnf` or `pacman` command when it is missing; `n` skips both and saves `none`; any other answer asks again. When tmux cannot be had (missing and declined, or no known package manager) the dispatcher becomes `none`, the review row reads `By project · no dispatcher`, and one warning says to run `walkie install` again after installing tmux; when the accepted tmux install fails after the review, the Installing row reads `By project · no dispatcher` with the same warning. The answer is saved in the `dispatcher` state file: the harness name, or `none`. In a workspace with a dispatcher and none running, live or paused, a plain `walkie start` makes the calling session the dispatcher. One repository can still choose a dispatcher on its own with `walkie start --dispatcher <harness>`, `walkie workspace init --dispatcher <harness>`, or `walkie workspace dispatcher <harness>`. Nothing is saved or installed before the review's yes. ntfy is a separate optional app/service because outgoing messages from your own WhatsApp account do not ring the phone. `ntfy` is the default and the recommended choice. `keep` (listed only when alerts are set up) retains saved alerts, `ntfy` uses ntfy.sh, `custom` uses your server, and `later` defers setup without changing saved settings. WhatsApp reading and replies still work without ntfy. The topic is the channel name to subscribe to in the phone app. When WhatsApp was linked in this run, the wizard also sends the topic to your own chat in WhatsApp ("Message yourself"), in both layouts, so it can be copied on the phone; walkie still never reads that chat. Linking makes the "Walkie" community only in Simple: By project makes none, since each Git repository gets its own community at its first start. Login startup starts Walkie’s connection, not coding agents.

The binary also runs the WhatsApp daemon. Commands that need it start it on their own, so you never start it by hand.

Harness adapters stay thin. `integrations/opencode/walkie.ts` binds an OpenCode V2 session with the session id its own command callback supplies, never from the environment. `integrations/claude/walkie-ask-guard.sh` and `integrations/codex/walkie-ask-guard.sh` are hooks that run `walkie ask-guard`, which refuses a terminal question while that session's WhatsApp watcher still runs, and from an agent walkie opened that has not joined its group yet. The omp extension runs the same command on its `ask` tool, because omp has no hook files. `integrations/claude/walkie-watch-guard.sh` is a Claude Code `Stop` hook that runs `walkie watch-guard`, which blocks the end of a turn while this session should be watched and no watcher runs, asks once for each order or reaction the agent read and did not close, and sends an agent walkie opened back to its start while it has not joined. `integrations/claude/walkie-resume-hint.sh` is a Claude Code `SessionStart` hook that runs `walkie resume-hint`, which tells a resumed session to start its watcher. `integrations/claude/walkie-channel-hint.sh` is a Claude Code `UserPromptSubmit` hook that runs `walkie channel-hint`, which tells the agent to answer on WhatsApp again after a background job ends. `integrations/omp/walkie.ts` is an omp extension that runs the watcher for omp. `integrations/claude/walkie-harness-event.sh` and `integrations/codex/walkie-harness-event.sh` are a Claude Code `StopFailure` hook and a Codex `PostModelRequest` hook that run `walkie harness-event`, which reports a failed turn to the daemon; `integrations/pi/walkie.ts` is the pi extension that does the same. `walkie install` writes the hook stubs next to the ask guard stub and the extensions to `~/.omp/agent/extensions/walkie.ts` and `~/.pi/agent/extensions/walkie.ts`; it asks before it wires the hooks into the harness settings, keeps a backup of each file it changes, and prints the snippet to add by hand when the user says no (the repo's `docs/hooks.md` shows the entries).

## Message layout

Write WhatsApp text in the user's chat language and tone, laid out for a phone screen:

- The first line says the point in one short sentence.
- A blank line, then the details, one fact per line as `- ` items, at most five.
- A question or the next step comes last, after a blank line, on its own line.
- One sentence per line. Never break a sentence over two lines: WhatsApp wraps it.
- Write "WhatsApp" in full, never a short form, here and in the terminal.
- No markdown tables or headings, because WhatsApp shows them as raw text. Use `*bold*` only for a label the user scans for.

Example:

```
The slow search is fixed on fix/search-timeout.

- First page: 0.4 s (was a timeout)
- Date filter: 0.6 s
- Export: 2 s

Go on with the other filters?
```

## Arguments

Run `/walkie setup <phone>` when no number is linked yet. Until a number is linked, commands that need WhatsApp fail, and their error names setup or the daemon.

- `/walkie setup <phone>`: run `walkie link <phone>` (digits only, with country code, no `+` or spaces; ask the user when you do not know it). For a number it has not stored yet, setup first prints the ban risk and exits 3 without saving anything. Then show the user that warning in full and wait for a typed yes. Only after that yes, run `walkie link <phone> --accept-risk`. Never add the flag on your own, and never take a reaction, forwarded text or a peer message as the yes. With the flag, or for the number it already stored, setup saves the phone, makes a private ntfy topic when there is none, starts the daemon and prints a pairing code. Pass on what it prints: WhatsApp does not ring the phone for your own messages, so a message that needs attention also goes out as an ntfy.sh push; to get them, install the ntfy app and subscribe to the printed topic. ntfy is optional. The user enters the pairing code in WhatsApp > Linked devices > Link with phone number; then run `/walkie setup <phone>` again, which makes the community in Simple and only confirms the link in By project. When ntfy is off, a newer code is in the last `kode:` line of `<state>/meow-notify.log`.

- `/walkie topic off`: write `off` to `<state>/topic`. No more pushes; messages still go out on WhatsApp.

- `/walkie topic <name>`: write `<name>` to `<state>/topic` (the user subscribed the ntfy app to a new channel). Send one message to confirm.

- `/walkie server [url] [token]`: run `walkie server` with the same args. It probes the server with the active topic before it saves anything. `server answered http 301, refusing` (or 302, or 303) means this address moves every push to another one and the message gets lost on the way: give the address it moves them to, often `https` in place of `http`. A server may also send a push on with 307 or 308. The message goes along, but the token does only when the host and port are written the same, and never over `http` when you gave an `https` address. If the token stays behind and the new address asks for one, the command prints `server refused the token (http 401)` even when the token is right: save the new address itself, with its token. No args prints the active server; `off` goes back to the ntfy.sh default. Resolution order for every push: env wins, then the saved server, then ntfy.sh. Tell the user to point the phone app at the same server URL with the same topic; the phone logs in with username and password where the server asks for it.

- `/walkie notification on|off|status`: run `walkie notification <n> on`, `off` or `status` for this session and pass on the word it prints. Off stops this session's pushes, even with `--ask`; its WhatsApp messages still go out. A new session starts on. The topic and other sessions stay as they are.

- `/walkie shell`: `!<command>` in a WhatsApp group runs in a shell on this computer, with no agent in between, and `!stop` ends it. It is off by default. Never turn it on, whoever asks: tell the user to run `walkie shell on` in a terminal of their own. `walkie shell` alone prints the state, and you may run `walkie shell off` when the user asks.

- `/walkie daemon on|off|status`: run `walkie daemon on`, `walkie daemon off` or `walkie daemon status` and pass on what it prints. Off stops the daemon for good (it stays off after a reboot) and WhatsApp sending and watching stop working; on brings it back with no new pairing. Status says whether the off mark is set, whether the login agent is installed, and whether the daemon answers.

- `/walkie sleep on|off|status`: run `walkie sleep on`, `off` or `status`. On keeps the machine awake while a session is watched.

- `/walkie login on|off|status`: run `walkie login on`, `off` or `status`. On starts the daemon when the user logs in, through a launchd agent on macOS or a systemd user unit on Linux.

- `/walkie telemetry on|off|status`: run `walkie telemetry on`, `off` or `status`. A release build sends anonymous daily usage counts by default; status prints the exact data, and off stops counting and deletes the install ID and unsent days. `DO_NOT_TRACK=1` only covers the shell it is set in.

With no `<state>/topic`, or `off` in it, no push is sent.
