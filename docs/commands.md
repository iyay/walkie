# Commands

This page lists the terminal commands, each typed after `walkie` and also printed by `walkie help`, then the words you send in a WhatsApp group.

## Set up walkie

| Command | What it does |
| --- | --- |
| `install [--custom] [--bundle <archive>]` | Set up walkie step by step, or change a setting. |
| `link [<phone> [--accept-risk]]` | Link WhatsApp. With no number it asks, shows the risk and links only on a typed `y`. |
| `alert [off]` | Set up phone alerts through ntfy, or stop them. |
| `status` | Show whether the daemon runs, and for which account. |
| `doctor [<n>] [--push]` | Name what is wrong and its fix. `--push` sends a test push. |
| `version` | Print the walkie version. |
| `help` | Print the command list. |

## Run sessions

| Command | What it does |
| --- | --- |
| `start [--harness <name>] [--harness-id <id>] [--model <model>] [--new] [label]` | Start a session here and print its number. It takes back this tab's stopped session. When it cannot pick one, it lists them under `REUSE AVAILABLE` and exits 3. `--new` skips both. |
| `start --dispatcher <harness>` | By project: name the agent that coordinates the workspace. |
| `start --replace-dispatcher <n>` | Replace dispatcher session n, after your yes. |
| `start --launch <group>/<token>` | Bind a native app's new conversation to its group. |
| `start --replace-app` | Make this app the workspace's app for this harness. |
| `up [start flags] [--stream \| --no-watch]` | Start or resume a session with exactly one watcher. |
| `ls` | List every session that holds a number. |
| `board <n> [--doing "<line>" \| --idle]` | Show what the workspace of session n says it does, or set your own line. |
| `stop <n\|all>` | Pause one session's watcher, or every one. |
| `resume [<n>] [--detach] [--offer <offer>] [--harness <name> --harness-id <id>]` | Wake a paused watcher, or take a stopped session over. |
| `resume all` | After a restart, reopen every session here. |
| `attach <n> --group <name>` | Move session n into an existing workspace group. |
| `close <n\|all>` | End a session for good, or every one. The harness keeps running. |
| `exit [<n>] [--harness OpenCode --harness-id <id>]` | Close the session, then end its harness. Codex returns a pending exit: read it with `exit --status <operation-id>`. OpenCode uses `walkie_exit`, then Ctrl+C. |
| `prune [all] [--yes]` | List the sessions that can never run again. `--yes` removes them. `all --yes` removes every session. |

## Work by project

| Command | What it does |
| --- | --- |
| `workspace status` | Show this folder's community, dispatcher and workers. |
| `workspace init --dispatcher <harness> [--backend herdr\|herdr-app\|tmux\|terminal\|rex\|ghostty]` | Record the workspace and start its agents. |
| `workspace dispatcher <harness>` | Give a workspace with no dispatcher one. |
| `workspace backend <name>` | Move this folder's workspace to another terminal. |
| `workspace remove [--workspace <id>] [--yes]` | List this folder's workspace. `--yes` removes it. |
| `agent start <n> [harness]` | Start one more worker for dispatcher session n. |
| `agent stop <n>` | Stop one managed agent. `stop` only pauses. |
| `agent stop --launch <workspace> <token>` | Forget a worker that has no terminal. |

## Change settings

| Command | What it does |
| --- | --- |
| `sleep on\|off\|status` | Keep the computer awake while a session is watched. |
| `sleep lid on\|off\|status` | Mac: stay awake with the lid closed. |
| `login on\|off\|status\|plan` | Start walkie at login. `plan` shows what is written. |
| `notification <n> on\|off\|status` | Allow or block one session's phone pushes. |
| `review <n> on\|off\|status` | Allow or block one session's review documents. |
| `shell [on\|off]` | Let `!<command>` in a WhatsApp group run in a shell. Off by default. `on` asks you in a terminal. Alone it shows the state. |
| `server <url> [token] \| off` | Use your own ntfy server for pushes, or go back to ntfy.sh. |
| `telemetry on\|off\|status` | Turn anonymous daily usage counts on or off, or show what is sent. |
| `feedback status` | Show your `/feedback` deliveries and their state. |
| `feedback retry <id>` | Send one failed feedback again. |
| `feedback configure --endpoint <https-url> < token-file` | Point feedback at another collector. |

## Run walkie from an agent

The agent runs these. You rarely type them.

| Command | What it does |
| --- | --- |
| `send <n> "<text>" ["<push text>"]` | Send to the session's group. |
| `send --start \| --done \| --ask \| --blocker` | Mark the message: work began, final answer, a question, or stuck. |
| `send --notify \| --notify-emergency` | Also push to the phone. Emergency pushes even when pushes are off. |
| `send --doc <file> \| --image <file>` | Send a file or a picture. |
| `send --review <file>` | Send a spec or plan. A `.md` file goes as a phone PDF. |
| `send --tip <id> [--tip-language <tag> --tip-text "<text>"]` | Attach one onboarding tip. |
| `send --feedback-invite [--feedback-language <tag> --feedback-text <text>]` | Invite feedback with a final answer. |
| `say <n> [send flags] "<text>"` | Send if the session is on WhatsApp, else print the text and say why. |
| `peer <from> <to> [--fyi] "<text>"` | Send one message to another session in the workspace. `--fyi` is news that wakes nobody. |
| `peer <from> <to> --order <id> ["<note>"]` | Hand on one of your orders. |
| `onboarding <n>` | Read tip context for the first answer. Changes nothing. |
| `settle <n>` | Close open reactions that need no answer. |
| `replies <n> [show\|accepted\|retry <id>] \| <n> accepted --all` | Inspect and resolve handoff attempts. |
| `reroute <item-id> --offer <offer-id> --to <n>` | Hand a held reply to another live session. |
| `reroute list` | List every held reply with its state and offer. |
| `watch <n> [--once\|--detach]` | Hand queued replies to the session's harness. |
| `transcribe <voice note>` | Print the text of one saved voice note. |
| `pane-state <n>` | Say whether the session's pane reads idle. Types nothing. |

## Update and recover

| Command | What it does |
| --- | --- |
| `daemon [state] [phone] \| on \| off \| status` | Run the daemon, or switch it on or off. |
| `update [--version <x.y.z>] [--bundle <archive>] [--rollback]` | Replace walkie and keep the old version on disk. |
| `recover [--backup <archive>] [--dir <state>]` | Restore a migrated install from its backup. |
| `migrate [--from <dir>] [--backup <dir>]` | Back up an old walkie install, then take it over. |
| `group-create status\|resolve <attempt> --group <jid>\|--not-created` | Inspect or resolve a group creation that ended unsure. |

## Send words in a group

These are not terminal commands. Send each one as its own WhatsApp message in a session group. `/stop`, `/resume`, `/close`, `/exit`, `/help`, `/hold`, `/send`, `/cancel`, `/new`, `/steer` and `/start` also work without the slash, in any case. A bare `start` with more words needs a harness or terminal word, so `start opus` stays an order.

| You send | What happens |
| --- | --- |
| A message | Reaches that session's agent only. |
| `?` | Replies with a short status of the session. Claude Code: a copy of the conversation answers, as for `/btw status`, and the agent keeps working. |
| `/stop` | Pauses the session's watcher. |
| `/resume` | Wakes a paused session. |
| `/new` | Starts a fresh conversation, where the harness takes it. |
| `/close` | Closes the session. The agent keeps running. |
| `/exit` (or `keluar`) | Closes the session once the agent is idle. While a turn runs, walkie refuses it: send `/exit` again when the agent is idle. Ends the agent only for Claude Code, omp or pi in a tmux or Rex pane. Any other agent keeps running. |
| `/rename [name]` | Renames the session everywhere. With no name walkie picks one. Needs the slash. |
| `/context` | Claude Code: shows how full the agent's context is. Needs the slash. |
| `/compact [instructions]` | Claude Code: compacts the context once the agent is idle. Needs the slash. |
| `/btw <question>` | Claude Code: a read-only copy of the conversation answers. The agent keeps working and does not see the question. Needs the slash. |
| `!<command>` | Runs a shell command in the session's folder and replies with its output, like `!git status`. No agent sees it. The output goes to WhatsApp as it is, secrets too. Off until you run `walkie shell on` in a terminal. |
| `!stop` | Ends the command that runs. |
| `/steer <message>` | Claude Code in a tmux or Rex pane: stops the current turn and sends the message now. Anywhere else it waits as a normal message. |
| `/hold`, `/send`, `/cancel` | Gather messages, then send them or drop them. |
| `/feedback <text>` | Send your thoughts to the walkie team. |
| `/help` | List every word that works in that group. |
| `/start <harness> <terminal>` | Start a session in a parked group of the community, or in a new one. A model and an effort can be added. Examples: `/start codex tmux`, `/start claude rex opus high`. |
| `/takeover [#<n>] <harness> <terminal>` | Move a session to a fresh agent, which cannot be OpenCode. It keeps its number and group. Add a model and an effort as in `/start`. In a session group it takes that session. In the Announcement, `#<n>` is required. A live old agent must be idle Claude Code, omp or pi in a tmux or Rex pane. An old agent that has ended needs no pane. Example: `/takeover claude tmux`. |
| `attach #<n>` | In a phone group that waits: move session n in. |
| A photo, voice note or file | Reaches the agent. A voice note arrives as text. |
| A forwarded message | Counts as reference material, never as an order. |
| An emoji, or a swipe-reply | Answers a question. A thumbs up is a yes. |
| A swipe-reply of `allow` or `deny` | Answers a permission prompt. No emoji does. In the Announcement, type `allow <code>` or `deny <code>`. |
| A new group in a community | Starts an agent. Name the group like `codex herdr` or `claude app`. |
| A message in the Announcement | By project: talks to the dispatcher. |
