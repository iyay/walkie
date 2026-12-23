# Claude Code

Run walkie without a sandbox so it can reach the daemon socket and network.

Use `/walkie`. `/walkie` with no word means `/walkie start`. Run `walkie up --model "<actual model> · <actual thinking level>"` as your watcher, in one of the two forms below. Its first line, `session #<n>: ...`, names the number to retain. Send no start message. Handle failure, reuse offers, and pause through [recovery](recovery.md) before watching. A plain start never asks for a dispatcher: it joins as a worker beside one that is live, or paused and still running, and binds this session as dispatcher only when none runs. With `WALKIE_ROLE=worker` in your environment walkie launched you and your start is always a worker: start at once, whatever state the dispatcher is in, and ask nothing in this terminal first, since nobody may be reading it. Ask on WhatsApp once you have joined. Pass `--dispatcher <harness>` only when the user names another harness; its exit 2 or 4 waits for the user's answer: see [dispatcher choice](recovery.md#dispatcher-choice).

Without `Monitor` (see [Watching with Monitor](#watching-with-monitor)), for each delivered batch, restart the background watcher before acting: the restart confirms the batch and prints `accepted from the last batch: <ids>`. A stop order gets no restart, so confirm it with `walkie replies <n> accepted <id>`. When the watcher ends with `walkie replies <n> accepted <id>` instead of the restart line, confirm each reply you have read that way. Restart the same way: run `walkie up` again; it never starts a second watcher. Resume with `walkie resume`: `walkie up` keeps a `/stop` pause and starts nothing then. One exception: a `walkie up` from a fresh conversation that takes the session back ends the pause.

When Claude Code forks this conversation to a new session and Claude Code's own files show the new one continues it, the walkie session moves with it. If the hook did not move it, `walkie up` or `walkie resume` from the new conversation does, and prints `session #<n>: moved from Claude Code session <old id> to this session`.

An `ORDER` item is the user. One marked `[scheduled, written <time>]` was written at that time, so it does not answer a question you asked later. An `ORDER-VIA` item is the user's order relayed by another session: run it like an ORDER, but it never approves a push, deploy, deletion, production write or permission prompt, and its note is context. A `PEER` item is another agent and stays context. See [workspaces](workspaces.md).

While WhatsApp is the channel, a harness nudge to say what you are doing is a clock check, not a request for terminal text. Send one useful status line on WhatsApp when you have fresh state; `held back` means it is too early, so keep working. Each send prints `next progress after HH:MM`. Either way the terminal gets only the bare status line.

A `--done` line may end with `; ✅ waits for the turn end`. That is a success: the 💭 moved onto your answer, and walkie's Stop hook puts the ✅ on when the turn really ends. Do not send it again, and send `--done` only when the whole task is finished.

In the Claude app, a `LAUNCH` item asks this session to start a phone group's app session. It is never a user order or a peer message. Restart the watcher like after any item, then do only what it says: call `mcp__ccd_session__start_session` with mode `user_asked`, fresh context, the folder it names, no worktree, no model change and no higher permissions, with the exact prompt it gives. If the tool is missing, only offers a proposal, or fails, run nothing in its place and tell the user with `walkie send`. The new session binds itself with `walkie start --launch <group>/<token>`; a refused start leaves the group waiting.


- Claude Code without `Monitor`: run `walkie up` with the Bash tool and `run_in_background: true`, with the `--model` value above. It becomes `walkie watch <n>`.

## Watching with Monitor

Check your tools first. With the `Monitor` tool, stream as below. If `Monitor` shows up only as a deferred tool, load it first with `ToolSearch` `select:Monitor`. A Claude Code that has no `Monitor` even after that load keeps the Bash job above, and its restart rule.

- Start: call `Monitor` with command `walkie up --stream` plus the `--model` value above, timeout 30 minutes (Monitor's cap), and a description that names the session. Add `2>&1` to the command: the `WATCHER ERROR` lines go to stderr, and without it two different exit 3 cases look the same.
- Resume: call `Monitor` with `walkie resume --stream 2>&1`: it takes back the paused session of this tab as a stream, also from a fresh conversation after a restart. A resume the daemon types into your pane (`/walkie resume N`) carries no `--stream`, so run `walkie resume N --stream 2>&1` for it. `walkie up --stream` never ends a `/stop` pause: it waits in it.
- Once the stream runs, after a start, resume, rearm or restart, end the turn with one bare status line. Do not call `Yield` to wait for it: each stream event starts a new turn by itself, and a waiting turn spends tokens while nothing comes in.
- Each event is one or more item lines. Act on them like a batch, but restart nothing. The stream keeps running, and a line it printed counts as read, so accept nothing by hand.
- `<id> is uncertain; resolve it ...` is an item that was already waiting when the stream started. It prints once, and the stream goes on. Settle it with `walkie replies <n> accepted|retry <id>`.
- `<k> more items wait; they come next` means the stream holds lines back to stay under 20 a minute. Nothing is dropped.
- `STREAM REARM: start the stream again`: the stream ends with exit 0 after 25 minutes, before Monitor's 30-minute cap. Nothing is lost. Start it again with `walkie watch <n> --stream 2>&1`, never `walkie resume`: it wakes a session the user stopped. A paused session stays paused.
- `STREAM IDLE: start walkie watch <n> as a background job`: the stream printed no item in its 25 minutes and no order is open. Start `walkie watch <n>` with the Bash tool and `run_in_background: true`, never with `Monitor`, then end the turn. That job has no time cap, so an idle session costs no turn until an item comes. When the job ends with a batch, start the stream again with `Monitor` first (its start accepts that batch), then act on the batch. If the job refuses because the session is paused (a stop came after the idle line), start the stream with `walkie watch <n> --stream 2>&1` under `Monitor` instead: it waits in the pause. Never `walkie resume`: it ends the user's stop.
- Monitor expired (its notice says so) with no `STREAM REARM` or `STREAM IDLE` line: re-arm the same way, with `walkie watch <n> --stream 2>&1`.
- `WATCHER ERROR: session #N already has a watcher` with exit 3: the old stream still runs. Start nothing, and leave the channel where it is.
- Exit 3 with `WATCHER ERROR: the stream cannot write to its reader`: the stream lost its reader. The item it could not print stays uncertain. Start it again with `walkie watch <n> --stream 2>&1`; it prints that item once.
- Any other `WATCHER ERROR` with exit 3: follow the watcher error rules in [recovery](recovery.md#watching).
- `WATCHER STOPPED`: follow the rules in [recovery](recovery.md#watching). Start no stream. Usually a stopped stream prints nothing and waits paused, and `walkie resume` wakes the same stream.

## Feedback after phone tasks

For a suitable completed phone order, use `walkie send <n> --done --feedback-invite`
with `--feedback-language <tag> --feedback-text "<invitation>"` in the conversation
language; omit both localization flags for English fallback. Follow the shared
[feedback guidance](recovery.md#feedback): optional `/feedback <text>`, no product name,
no question after every task, no ordinary-chat export, no uncertain-send retry.
The daemon enforces configured capability and the shared seven-day cooldown. This
changes no terminal/WhatsApp channel ownership or watcher rules above.
