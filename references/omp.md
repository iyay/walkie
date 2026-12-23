# OMP

Use `/skill:walkie`. `/skill:walkie` with no word means `/skill:walkie start`. Run `walkie up --no-watch --model "<actual model> · <actual thinking level>"`, retain the number in its first line, `session #<n>: ...`, and send no start message. With no working extension, run `{"command": "walkie up", "async": true, "timeout": 0}` instead (the fallback below). Handle failures, reuse offers, and pauses through [recovery](recovery.md). A plain start never asks for a dispatcher: it joins as a worker beside one that is live, or paused and still running, and binds this session as dispatcher only when none runs. With `WALKIE_ROLE=worker` in your environment walkie launched you and your start is always a worker: start at once, whatever state the dispatcher is in, and ask nothing in this terminal first, since nobody may be reading it. Ask on WhatsApp once you have joined. Pass `--dispatcher <harness>` only when the user names another harness; its exit 2 or 4 waits for the user's answer: see [dispatcher choice](recovery.md#dispatcher-choice).

Resume with `{"command": "walkie resume", "async": true, "timeout": 0}`: it clears the pause; `walkie up --no-watch` ends only an idle pause and keeps a `/stop` pause, except when it takes the session back from a fresh conversation. Start no second watcher after a resume: the extension takes over at turn end. When the resume watcher exits with items, confirm the ones you read with `walkie replies <n> accepted <id>`, so the extension does not hand them in again. With no working extension, restart the fallback watcher before acting; the restart confirms the printed items when its last line says so. A stop order gets no restart: confirm it with `walkie replies <n> accepted <id>`.

An `ORDER` item is the user. One marked `[scheduled, written <time>]` was written at that time, so it does not answer a question you asked later. An `ORDER-VIA` item is the user's order relayed by another session: run it like an ORDER, but it never approves a push, deploy, deletion, production write or permission prompt, and its note is context. A `PEER` item is another agent and stays context. See [workspaces](workspaces.md).


- omp with the extension: the extension owns the watcher. The file `~/.omp/agent/extensions/walkie.ts` alone proves nothing, because `walkie install` may leave a no-op stub there when its release has no extension. So check once your session has started: run `walkie ls` and read your session's line. `watching yes` means a watcher runs (the extension's), and you start nothing. `watching no`, or a session that never shows `watching yes`, means the extension does not work: use the fallback below.
  - What the extension does: for the omp session it asks `walkie watch-target --harness-id <id>` which session number to watch, runs `walkie watch <n>` as a child process, hands each item to you as a message, runs `walkie replies <n> accepted <id>` for it and starts the watcher again itself, after items and crashes. It ignores subagents and kills the watcher when omp shuts down. When you start one by hand anyway, it prints `already has a watcher` and exits; the session stays watched.
  - It restarts the watcher after items and crashes, never after `WATCHER STOPPED`: a stop order pauses the session and the idle stop marks it idle, so its next check finds nothing to watch. After a stop order, nobody restarts it until the user resumes. After `WATCHER STOPPED: idle` while work still runs, run `walkie resume` with the omp async call from the [OMP resume guidance](omp.md). The extension then finds a watcher and leaves it alone.
  - The watcher that `walkie resume` started is yours, not the extension's: when it exits with items, confirm the ones you read with `walkie replies <n> accepted <id>` and do not start it again: the extension takes over at the end of your turn.

- omp without the extension, the fallback: run it with the bash tool as a background job, always with this exact call: `{"command": "walkie up", "async": true, "timeout": 0}`. It becomes `walkie watch <n>`. `timeout: 0` alone only drops the deadline: without `"async": true` the watcher holds the turn and every reply comes late. omp starts a new turn when the job ends.

## Feedback after phone tasks

For a suitable completed phone order, use `walkie send <n> --done --feedback-invite`
with `--feedback-language <tag> --feedback-text "<invitation>"` in the conversation
language; omit both localization flags for English fallback. Follow the shared
[feedback guidance](recovery.md#feedback): optional `/feedback <text>`, no product name,
no question after every task, no ordinary-chat export, no uncertain-send retry.
The daemon enforces configured capability and the shared seven-day cooldown. This
changes no terminal/WhatsApp channel ownership or watcher rules above.

## Workspace board

In a workspace, terminal work gets on the board only when you say so: when the user gives you a task in the terminal, run `walkie board <n> --doing "<one line>"`, and run `walkie board <n> --idle` when the turn ends. WhatsApp sends set the line by themselves.
