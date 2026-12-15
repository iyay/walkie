# walkie for pi

A small pi extension that tells walkie how each turn ended, so walkie can say so on WhatsApp.
It has no watcher and sends no replies. It only handles `turn_end`.

| `turn_end` outcome | Action |
|---|---|
| `error` | Run `walkie harness-event --harness pi failed` with `{"id","kind","text"}` on stdin. `text` is `message.errorMessage`, and `kind` is read from it (`error` when it matches nothing). |
| `completed` | Run `walkie harness-event --harness pi ok` with `{"id"}` on stdin. |
| `aborted` | Nothing. The user pressed Escape. |

The session id comes from `ctx.sessionManager.getSessionId()`. The call never waits for walkie
and never throws into pi, so a slow or missing walkie cannot hold up a turn.

## Requirements

- pi (`@earendil-works/pi-coding-agent`) with the extension API.
- The `walkie` binary on `PATH`, with the `harness-event` command.

## Install

`walkie install` writes `walkie.ts` to pi's extensions folder (`~/.pi/agent/extensions/`).
Restart pi after it. Do not copy the file by hand: a later `walkie install` refuses a file it
did not write.

## Tests

```
cd integrations/pi && bun test
```

The tests put a fake `walkie` script first on `PATH`. They never touch the installed binary,
its daemon or its state folder.
