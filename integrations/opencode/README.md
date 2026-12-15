# walkie for OpenCode

An OpenCode plugin that binds one walkie session to one OpenCode session, so WhatsApp
replies land in the conversation that started it.

## What it adds

- **`/walkie`** starts a session. The plugin takes the real `sessionID` from the command
  call and runs `walkie start --harness OpenCode --harness-id <sessionID>`. The session gets
  its own number, its own WhatsApp group named after the project folder, and its own reply
  queue. The id is never guessed and never read from the environment.
- **`walkie-launch`** is the command a session started from the phone uses to bind its tab.
  Run `opencode service restart` once after `walkie update`, so the service loads it. Close
  any tab a launch opened before that restart and answer the group again.
- **`walkie_exit`** is the tool the agent uses to close its walkie session. See [Exit](#exit).

## Requirements

- OpenCode 2.2.0 or newer, with the V2 server plugin API.
- The `walkie` binary on `PATH`.
- The OpenCode background service running on this machine. walkie finds it with
  `opencode service status` and never starts a second one.

## Install

`walkie install` writes the plugin to `~/.config/opencode/plugins/walkie.ts`. Restart the
OpenCode service, then run `/walkie` in a session.

If you copied `walkie.ts` there by hand before, remove it first: `walkie install` refuses a
file it did not write.

## Permission requests

While a session is watched, the plugin sends a permission request to WhatsApp only when it
can show you exactly what you would allow:

- the action is `shell`, `edit`, `webfetch`, `read` or `external_directory`;
- it comes from the OpenCode tool that matches that action;
- a shell request carries its whole command line.

Everything else stays in the terminal: skills, subagents, browser steps, MCP tools, unknown
actions, and any request marked as automation.

Swipe-reply `allow` to approve once, or `deny` to reject. The terminal dialog stays open
the whole time and the first answer wins. With no answer in 10 minutes, nothing is sent
back and the dialog waits in the terminal.

## Exit

The agent runs `walkie_exit` for an exit order. The tool takes the session id from its
execution context, never from its arguments, so it can only close its own session:

```
walkie exit [<n>] --harness OpenCode --harness-id <sessionID>
```

walkie checks the id against the stored binding and closes only that session: the watcher
stops, walkie leaves the group and the chat is deleted. Anything else is refused before a
change is made.

The plugin never ends OpenCode. After the close, press Ctrl+C in the terminal yourself; the
output names the command that resumes the session. If `walkie_exit` is not available, report
that and leave both the WhatsApp session and OpenCode running; do not close the session
another way.

A WhatsApp message that is only `exit`, `/exit` or `keluar` is handled by the daemon: it
closes the session and OpenCode keeps running.

## Replies

A reply counts as delivered only when OpenCode confirms it took the message. Anything else
is marked uncertain and is never retried on its own. Settle it yourself:

```
walkie replies <n>                  # list attempts and their state
walkie replies <n> show <id>        # one attempt in full
walkie replies <n> accepted <id>    # it did land
walkie replies <n> retry <id>       # it did not; a retry may deliver a duplicate
```
