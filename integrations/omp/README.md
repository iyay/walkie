# walkie for omp

An omp extension that runs the walkie watcher for you. Without it the agent has to start
`walkie watch <n>` again after every batch of replies, and agents forget to.

## What it does

The extension runs for the main agent only. Subagents are ignored.

- **Binds the session.** On `session_start`, `session_switch` and `turn_end` it asks
  `walkie watch-target --harness-id <id>` which session to watch and starts `walkie watch <n>`
  as a child process.
- **Follows the conversation.** A new session id (`/new`, `/fork`, `/resume`) stops the old
  child, so replies never reach the wrong conversation. `session_shutdown` stops it too.
- **Hands replies in.** Delivered items go to the agent, each one is confirmed with
  `walkie replies <n> accepted <id>`, and the watcher starts again.
- **Restarts the watcher.** An unexpected exit is retried after 1 s, doubling up to 60 s. A
  stopped or paused session is left alone until `walkie resume`.
- **Forwards permission prompts.** While the session is watched, a tool that waits for
  approval sends one `walkie send <n> --ask` to WhatsApp. omp lets no extension answer the
  prompt, so you still answer it in the terminal.
- **Moves questions to WhatsApp.** While the session is watched, the `ask` tool is refused
  with walkie's reason (`walkie ask-guard`), so the question goes to the group. An agent
  walkie opened that has not joined its group yet is refused too, and told to join first. On
  any doubt the question is let through.

The restart rules live in one function, `decideEnding`, in `walkie.ts`.

## Requirements

- omp (`@oh-my-pi/pi-coding-agent`) with the extension API.
- The `walkie` binary on `PATH`.

## Install

`walkie install` writes the extension to `~/.omp/agent/extensions/walkie.ts`. Restart omp
after it.

Do not copy the file by hand: a later `walkie install` refuses a file it did not write. If
omp was set up before this extension existed, run `walkie install` once more.

## Tests

```
cd integrations/omp && bun test
```

The tests use a fake `walkie` on `PATH`. They never touch the installed binary, its daemon or
its state folder.
