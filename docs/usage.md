# Daily use

## Start a session

Type `/walkie` in the agent. It registers the session, makes its session group and starts the watcher. It sends the pin and one line that names the agent, its model and its effort; a failed start says why. A harness session that already owns a session gets that number back; `--new` makes a new one.

## Take over a stopped session

A new session of Claude Code, Codex, OMP, pi and OpenCode can pick up a session whose own harness session stopped, keeping its group and replies; a session of one harness is never offered to another.

`walkie start` takes back the one stopped session that is clearly this tab's, once its old agent is gone. It prints the number and a `moved from` line and exits 0. When it cannot pick one, it prints `REUSE AVAILABLE` with each session and an offer, makes nothing and exits 3, and the agent asks which one to reuse:

- Yes: `walkie resume <n> --offer <offer>` (in OpenCode, the `walkie_reuse` tool) stops the old watcher and moves the session to the new harness session, also from another Codex home. It prints `moved from Codex thread <old thread>` or `moved from <harness> session <id>`.
- No: the same start with `--new`, like `walkie start --harness Codex --harness-id "$CODEX_THREAD_ID" --model "<model> · <thinking level>" --new`.

An owner that is still alive, or one walkie cannot check, keeps its session; an offer for a session that changed says `not the session that was offered` and moves nothing.

## Reply from your phone

Reply in the session group; a message anywhere else reaches no session.

| You send | Result |
|---|---|
| `?` alone | A short status. In a Claude Code session a copy of the conversation answers, and the agent keeps working |
| A photo | Arrives with its caption |
| A voice note | Becomes text on your Mac first (needs macOS Speech and ffmpeg). On failure it reads `(transcript failed: <reason>)` |
| A video or document | Arrives with its caption. Video frames and audio are not read; walkie downloads documents and the agent reads them with its own tools |
| A forward | Arrives as `REFERENCE`, never an order |
| A message you scheduled in WhatsApp | Arrives when WhatsApp posts it, marked `[scheduled, written <time>]`, so the agent knows you wrote it earlier. It never answers a permission prompt. Delete it before its time and the agent never sees it. If walkie is unlinked before that time, WhatsApp still posts it, but the agent does not get it |

Downloads take at most 25 MiB per file and 60 seconds. A failed one arrives as `(not downloaded)`: send it again, or reply as text.

A thumbs up is a yes. React on the question or swipe-reply to it; a push or deploy takes an emoji only that way. No emoji approves a destructive command or a production database write: type your yes. A permission prompt takes no emoji; see [Permission prompts](permissions.md).

A spec or plan that waits for your yes comes with `walkie send <n> --review <file>`: a markdown file arrives as a phone-sized PDF made with Chrome, Edge or Chromium, or as markdown when none can print it. Tell the agent not to send these and it runs `walkie review <n> off`.

## Hold several messages as one

Send `/hold` before forwarding a report that spans several messages. The agent is not woken. Your own instructions join the same package. React 👍 on a held message to send everything through it as one order, or ❌ to cancel that prefix. `/send` sends all and `/cancel` cancels all. During a hold, session words such as `/resume` and `/exit` ask you to send or cancel first. A hold survives a daemon restart and has no timer.

## Pause a session

`/walkie stop` pauses this session's watcher; its group, number and harness binding stay. `/walkie stop all` pauses every session, and `/stop` alone in the group pauses one (while the agent works, it goes to the agent as an order). `/walkie resume <n>` runs `walkie resume <n> [--detach]` in the same group.

The watcher runs until you pause, close or exit the session, turn the daemon off, or 6 hours pass with no message. A daemon restart or a `walkie update` does not end it.

## Waking a paused session from WhatsApp

Send a message that is only `/resume` or `resume` (any case) in a paused group. The daemon runs `walkie resume <n>` as the session's own harness. The word never reaches the agent; a `resume` sent while the watcher runs is an ordinary order. Every supported harness wakes this way:

- Codex and OpenCode wake through their detached watcher, a Codex session only while its thread runs.
- A Claude Code, omp or pi watcher stays running and waits paused (`walkie ls` shows `· paused · waiting resume · watching no`). The resume prints `session #N: the paused watcher took over`, and the agent wakes at the next order.
- With no paused watcher and the owner running, walkie takes the resume command, `/walkie resume N` (`/skill:walkie resume N` for omp and pi), and types it into the owner's own pane once that pane reads idle. A busy pane is checked every 10 seconds for up to 10 minutes.

On Linux, a login service from an older walkie needs `walkie login on` once more, or a daemon restart stops the woken watcher.

When a waiting watcher stops idle, walkie itself sends one message to the group, with a loud push: `/resume` wakes it.

The daemon answers in the group with these `*walkie:*` lines and no push:

- `Session #N is watched again.`
- `Session #N is busy; walkie will type the resume when it is idle.`
- `Typed resume into session #N's pane, but it is not watched yet.`
- `Session #N stayed busy for 10 minutes; type <command> in its own terminal.`
- `Session #N (<harness>) cannot be reached from WhatsApp. Type <command> in its own terminal.`
- `Session #N (<harness>) cannot be reached: it runs in a background process walkie cannot type into.`
- `Session #N has no harness walkie can wake. Type walkie resume N in its own terminal.`
- `The Codex thread of session #N has stopped.`
- `Could not wake session #N: <error>`

`walkie resume N` from another terminal or agent hands over to the daemon when its caller is of another harness, or the same harness on a paused session; the same harness on a session with no pause mark keeps its usual answer. It prints `Handed to walkie; it types the resume into #N's pane when it is idle.` or exits 1 with `session #N is already watched`, `a resume for #N already waits`, `session #N has no resume walkie can deliver`, `walkie daemon is not running`, or `Session #N (<harness>) cannot be reached. Type <command> in its own terminal.`

## Restart after a reboot

Run `walkie resume all` in this terminal. It reopens every dead session's harness on its exact conversation, dispatchers first, and starts its watcher. A session counts as restored only when both are back. A session that prune removed cannot come back. See [recovery](../references/recovery.md#after-a-restart-walkie-resume-all).

## Close, exit or prune a session

`/walkie close` ends a session for good: the agent runs `walkie close <n>`, which stops the watcher, parks the group and frees the number. A parked group is renamed `walkie free <k>` and archived, and a later start can take it back (see [recovery](../references/recovery.md)). The agent keeps running. `/close` alone in the group does the same once the agent is idle, and `walkie close all` closes every session. A close that says `NOT CLOSED` keeps the session.

`walkie exit` closes the session, then ends the harness where walkie can. From the group, send `/exit`, `exit` or `keluar` alone. From the group it ends only Claude Code, omp and pi; Codex and OpenCode keep running, and you end them yourself.

| Harness | `walkie exit` |
|---|---|
| Claude Code, omp, pi | Ends the agent when walkie can read its tmux or Rex pane |
| Codex CLI | Returns a pending operation ID; the daemon closes walkie, sends `/quit` and confirms the process stopped. `walkie exit --status <operation-id>` shows 0 completed, 2 pending or 1 failed |
| OpenCode | The agent runs `walkie_exit`, which tells you to press Ctrl+C. OpenCode keeps running |

Managed Codex launches use `--no-daemon` only when Codex supports it; the walkie daemon stays on.

`/exit` from the group is refused while the agent works, shows a draft or a running turn, or during a hold. With an open dispatcher, the closing note goes to the Announcement and the group is parked; otherwise the note is written in the group, which walkie leaves.

`/walkie prune` finds sessions that can never run again: their owner stopped, or the folder never got a harness record and has sat for 5 minutes. Without `--yes` it only lists them. A record walkie cannot check is listed and kept, and `all --yes` removes that one too. `--yes` stops the watcher, leaves the group, deletes the chat and frees the number. `walkie prune all --yes` removes every session, dead or alive.

## Words walkie answers in a group

Send `/help` alone to list every word; the full list is in [Commands](commands.md). The reply never reaches the agent. Words work with or without the slash, except `?`, `!<command>` and `keluar` (no slash) and `/rename`, `/context`, `/compact`, `/btw` and `/takeover` (slash only).

| Word | Result |
|---|---|
| `/new` | A fresh conversation, where the harness takes it |
| `/rename [name]` | Renames the session everywhere; with no name, walkie picks one |
| `/context` | Claude Code: how full the context is, like `Context: 102k / 200k (50%)` |
| `/compact [instructions]` | Claude Code: types `/compact` into the idle agent's pane |
| `/btw <question>` | Claude Code: a read-only copy of the conversation answers; the agent keeps working and does not see it |
| `!<command>` | The output of a shell command, like `!git status`; no agent sees it |
| `!stop` | Ends the command that runs |

`/new` resets an idle Codex CLI in its own tab. It needs a tmux or Rex pane walkie owns and reads, with no draft, dialog, running turn or pending `/hold` package. See [Codex instructions](../references/codex.md#new-conversation-in-the-same-tab).

## Run a shell command from the phone

`!<command>` is off until you run `walkie shell on` in a terminal of your own and answer `y`. One switch serves every session on the computer, and `walkie shell off` works from anywhere. Whoever can write as you on WhatsApp can then run what you can run, and walkie asks nothing first.

- Write the `!` right before the command. `! important` and `!!!` go to the agent.
- It runs with `bash -c` in the folder the session started in, every time, so a `cd` does not last. There are no aliases and no input: a command that asks for a password fails or waits until the limit.
- One command runs at a time per session, for at most 10 minutes. `!stop` ends it. It also ends with its session, on a takeover and when the daemon stops.
- The reply shows the exit code, the time and the output. A long output keeps its end. `!<command> > out.txt` keeps all of it on the computer.
- After more than 30 seconds a push follows. It says the exit code and the time only.
- A message that comes more than 2 minutes late, a scheduled one and a forward never run.
- `walkie update`, `install`, `login` and `daemon` (all but `daemon status`) are refused, since they can stop the daemon that runs your command.

The output goes to WhatsApp as it is, so `!env` shows your secrets in the group.

## Start a session from a phone group

Name what to start in a new group of a community, like `codex herdr`, or send `/start` with a harness and a terminal, like `/start codex tmux`, in a session group or an Announcement a dispatcher holds. It takes a parked group when one is free, else a new group. With no harness or terminal it lists what this machine offers.

- Terminal: `codex herdr` is the Herdr TUI and `claude herdr-app` the Herdr desktop app. `claude ghostty` opens a Ghostty tab, on macOS only; walkie cannot type into Ghostty tabs yet.
- Model and effort, in any order: `claude opus high rex`, `codex gpt-5.5 xhigh tmux`. Effort words: `off`, `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`, `auto`; each harness takes only its own. Flags: `--model` and `--effort` (Claude Code), `-m` and `-c model_reasoning_effort=` (Codex), `--model` and `--thinking` (omp, pi). OpenCode and an app group take neither.
- App: `codex app` or `claude app` (`native` works too) starts a new conversation in the app this workspace registered for that harness (`walkie start --replace-app` inside another app switches it). Each app first asks you to trust a new folder; walkie never answers that. On failure walkie never opens a terminal instead. See [workspaces](../references/workspaces.md#groups-that-ask-for-an-app).

## Run several sessions in one project

Sessions of one project share a workspace (a community, its Announcement, a group per session) and a board of what each does. Other agents read the board as context, never as an order. See [workspaces](../references/workspaces.md).

### Set up a workspace

`walkie workspace init --dispatcher <harness> [--backend herdr|herdr-app|tmux|terminal|rex|ghostty]` in a project folder records its workspace and starts the dispatcher and one worker. Each agent starts with its harness's built-in launch command:

| Harness | Built-in launch command |
|---|---|
| Claude Code | `claude --dangerously-skip-permissions "/walkie start"` |
| Codex | `codex --yolo "$walkie start"` |
| omp | `omp --yolo "/skill:walkie start"` |
| pi | `pi "/skill:walkie start"` |
| OpenCode | `opencode --yolo` |

A managed launch that uses a built-in command never asks for permission; pi asks nothing and carries no flag. A `launch.json` in the state folder only overrides a built-in command. An override keeps its command, but walkie adds its harness's no-permission flag when the entry lacks it, in memory only, since walkie never writes `launch.json`. After `walkie update`, run `opencode service restart` once.

### Start a worker

A plain `walkie start` never asks and never launches. With a live dispatcher it joins as a worker. With none (a new workspace, one that is down, or one of another harness) the caller becomes the dispatcher and takes the Announcement. `--dispatcher <harness>` launches that harness, and asks once more before ending a running one of another harness. With the By project layout, a start in a folder with no workspace makes one first.

### Work without a dispatcher

A dispatcher is optional. A workspace made while the install saved `none` records `none`: its starts, `walkie resume all` and phone-made groups launch no dispatcher. The install answer decides only workspaces made after it. `walkie workspace status` shows `dispatcher none`, and its Announcement reaches no agent. Add one with `walkie start --dispatcher <harness>` or `walkie workspace init --dispatcher <harness>` on a fresh repository, or `walkie workspace dispatcher <harness>` on a `none` workspace. Only a `--dispatcher` name walkie does not know keeps asking, with exit 2.

### Let the dispatcher start agents

A managed launch hands the agent `WALKIE_WORKSPACE` and `WALKIE_ROLE`. The dispatcher may split your task and start a worker per part unasked.

| Command | Result |
|---|---|
| `walkie agent start <n> [harness]` | Starts one more worker for dispatcher session n |
| `walkie agent stop <n>` | Stops one managed agent, after you ask in words |
| `walkie agent stop --launch <workspace> <token>` | Forgets a worker that has no terminal and no longer runs |

Agents reach each other with `walkie peer <from> <to> "<text>"`. It arrives as a `PEER` item: another agent's context, never the user. It never approves a push or rings your phone. Agents make every Git worktree in `~/.wwt/<repo>/<name>` with `git worktree add`, never inside or beside the repository.

From a dispatcher or worker shell, `close`, `stop`, `prune`, `agent stop` and `workspace remove` act only on that shell's own workspace.

### Remove a workspace

`walkie workspace remove` in a project folder removes that folder's workspace; `--workspace <id>` names one from anywhere. Without `--yes` it changes nothing: it lists the workspace and every bound session as `working:` or `idle:` with the reason. With `--yes` it refuses only while another session's agent is at work on screen, with `session #N is working: <reason>`. Otherwise it ends every other session, leaves every group with the Announcement last, ends your own session and removes the record. A failed step stops the run; run it again to continue. If WhatsApp refuses the Announcement leave, deactivate the community on the phone and run it again.

In the Announcement, an order that only says `remove workspace` makes the dispatcher ask once. Only your typed yes runs `walkie workspace remove --yes`; an emoji is never that yes. `/exit` alone checks and asks; a second within 2 minutes removes the workspace. `/close` there is refused.

## Find out why messages stopped

The doctor command looks at the daemon, group creation, pushes, hooks, sessions, the workspace and the outbox, names the fix for each problem, and changes nothing. See [recovery](../references/recovery.md).
