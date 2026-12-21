# Hooks

What `walkie install` writes for Claude Code, Codex, omp, pi and OpenCode. The permission hook is on the [permissions page](permissions.md).

## Wire the hooks

`walkie install` writes hook files to `~/.claude/hooks/` and `~/.codex/hooks/`. It asks before editing `~/.claude/settings.json` and `~/.codex/hooks.json`, with a backup. If you decline or it cannot write a file, it prints the entries to merge.

`walkie update` writes a hook file this version brings that you do not have yet, only for harnesses you already installed. It adds the settings entry only when that settings file already runs a walkie hook. The same rule lets it add `fork` to an older `resume|clear` matcher. The file is written either way, but without the entry the harness never runs it: any other settings file gets these hooks only when you run `walkie install` again; update prints that. Codex skips a new hook until you trust it: open `/hooks` once.

## Ask on WhatsApp

The session asks on WhatsApp while WhatsApp is the channel (the side you last wrote from), and while the terminal is the channel the agent asks there in plain text.

`walkie-ask-guard.sh` refuses the harness's own question tool while the session's watcher runs, and from an agent walkie opened that has not joined its group yet: `PreToolUse` with matcher `AskUserQuestion` (Claude Code) or `^request_user_input$` (Codex). The omp extension checks omp's `ask` tool the same way.

## Keep the watcher running

| Claude Code command (script) | Event | What it does |
|---|---|---|
| `walkie watch-guard` (`walkie-watch-guard.sh`) | `"Stop"` | While the session should be watched and no watcher runs, blocks the turn once and tells the agent to start one. While the agent has unclosed orders or reactions, blocks once per item and tells it to send its last message with `--done` or `--ask`, which quotes the order. While an agent walkie opened has not joined its group, blocks once a turn and tells it to finish its start. |
| `walkie watch-guard` (same script) | `PreToolUse` | Never blocks. Reminds the agent to run `walkie up` again, only while the session should be watched, no watcher runs and you were handed a batch of replies. |
| `walkie resume-hint` (`walkie-resume-hint.sh`) | `"SessionStart"`, matcher `resume\|clear\|fork` | Tells a resumed session to start its watcher. After `/new`, `/clear` or a fork it moves the WhatsApp session to the new conversation (a fork only when Claude Code's own files show it continues the old one). |
| `walkie channel-hint` (`walkie-channel-hint.sh`) | `"UserPromptSubmit"` | A finished background job makes Claude Code send a prompt you did not type. This tells the agent to answer on WhatsApp when the session has a group, is not paused or idle, and the daemon is on. |
| `walkie-skill-seen.sh` | `PreToolUse`, matcher `Skill` | Notes each skill the agent loads. The next `--done` or `--ask` answer ends with a `> skills used:` quote. |

The resume hint and the channel hint only tell the agent what to do. Neither one wakes a session you paused or one that went idle.

**omp.** `walkie install` writes `~/.omp/agent/extensions/walkie.ts`, which runs the watcher and restarts it after replies and crashes. After a stop order it stays stopped until you resume. Restart omp after the install and check `walkie ls` shows `watching yes`; if it does not, run `walkie install` again and restart omp. Without it, the agent starts the watcher as a background job, the fallback. See `integrations/omp/README.md`.

## Know when a harness stops or a turn fails

Every 30 seconds the daemon may send the group one of two messages, from walkie, not the agent. Both mark the open orders ⚠️ and push loud, even with pushes off.

- `*walkie:* <Harness> stopped.` A harness walkie once saw alive is gone (Claude Code, Codex, OMP, pi, Agent; not OpenCode). It adds the last error and the command to start the session again, when walkie has them.
- `*walkie:* <Harness> turn failed: <kind>.` An API, quota, auth or network error failed a turn. It adds the error text and ends with `Reply here to try again.` Once per order at most.

A turn failure from Codex, omp, pi or OpenCode waits 2 minutes and is dropped when a good turn follows, while a Claude Code turn failure is told at once.

A harness reports a failed turn through `walkie harness-event`: Claude Code from `~/.claude/hooks/walkie-harness-event.sh` on `StopFailure`, Codex from `~/.codex/hooks/walkie-harness-event.sh` on `PostModelRequest`, omp from its extension, OpenCode from its plugin, pi from `~/.pi/agent/extensions/walkie.ts`; restart pi after the install.
