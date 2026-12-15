# Permission prompts

How a Claude Code or Codex permission prompt reaches WhatsApp, and how to answer it.

## Set up the hook

`walkie permission-guard` is a `PermissionRequest` hook for Claude Code and Codex. After your yes, `walkie install` adds `walkie-permission-guard.sh` to the harness settings with `"timeout": 660`, so the harness never cuts the 10-minute wait short.

Prompts reach WhatsApp only while the session's watcher runs; with none, nothing is sent, not even the ntfy push. A managed launch with the built-in command starts with its no-permission flag and never reaches the hook.

## Read the prompt

The message says `A tool waits for your permission.` with the tool, up to five short lines of what the call will do (a cut shows `(+N lines more)`, `(+N fields more)` or `(+N files more)`), a line that `allow` runs this one call only, and a push. A shell call outside the sandbox adds `Sandbox: off`. `⏎` marks a real line break inside a value, and `allow` runs every line.

`Part of this call is not shown. Check the terminal before you allow.` appears unless every field was shown exactly as given. These turn it on: a non-ASCII character, a value cut, cleaned or folded, a field left out, a formatting character (backtick, `*`, `_`, `~`; a key with `_` warns through this rule), a dropped trailing line break, an empty key or value, a string that reads as JSON (`true`, `null`, a number, a list), a key with characters other than letters, digits, `_`, `-` and `.`, a combining mark on anything but a letter or digit, or a rewritten network-access description.

## Answer a prompt

Swipe-reply `allow` or `deny` within 10 minutes; an emoji never answers. walkie says `Allowed for #<n>.` or `Denied for #<n>.` With no answer in time, the prompt waits in the terminal. In a session group a typed `allow` or `deny` goes to the agent as an ordinary order.

- Claude Code shows its prompt in the terminal too; answer there and a later WhatsApp answer goes nowhere.
- Codex hides its prompt while the hook waits and shows it if no answer comes. Trust it once in `/hooks`.

## Answer in the Announcement

The Announcement is the community group where the dispatcher listens. A dispatcher's own group is its Announcement, so its prompts go there with a code, and a swipe-reply does not answer them. If WhatsApp refuses the prompt in a session group, walkie sends it once to the workspace Announcement with the line `- Session: #<n> <name>`. A send whose result never came back may already be in the group, so it never falls back. The step is skipped when the workspace has no Announcement with a dispatcher bound.

A swipe-reply in the Announcement has no text, so each prompt has a code: the session number and three random characters, like `5k7q`. Within 10 minutes, type `allow <code>`, `deny <code>`, `allow <n>` or `deny <n>` with the session number. Any word after it makes the message an ordinary order.

| Typed | Result |
|---|---|
| `allow <code>` | Answers the open prompt that printed the code, if sent after it opened. |
| `allow <n>` | Answers when that prompt is the session's only prompt sent there in the last 10 minutes and opened before your message. Not in the first 10 minutes after a restart. |
| Refused `allow <n>`, an open prompt with a code | Reply `#<n> has a permission prompt waiting above. Type the code on its last line.` |
| Refused `allow <n>`, a prompt with no code | Reply `#<n>: answer that prompt in the terminal.` |
| A code shown on two prompts, older than its prompt, or whose prompt ended in the last 20 minutes or has no wait | Answers nothing; a reply says so. |
| Anything else, such as a code no prompt showed (a typo) | An ordinary order. |

A message that already answered a prompt, a forwarded one and one that quotes another never answer.

## When no chat is available

If no chat can carry the prompt, or WhatsApp or the daemon is down, you get one ntfy push, `A tool waits for your permission in the terminal.`, with the project folder and session number. It replaces the `WhatsApp is unavailable` push.
