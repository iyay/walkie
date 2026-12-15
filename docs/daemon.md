# The daemon

How the daemon links walkie to WhatsApp: its risk, limits, group names and recovery.

## Link the daemon

`walkie link` links the daemon as a linked device: enter its pairing code in WhatsApp > Linked devices > Link with phone number. Each session then gets its own group, in a "Walkie" community (Simple) or its repository's community (By project).

`walkie daemon off` stops sends and watching until `walkie daemon on`.

## Know the ban risk

The daemon uses whatsmeow, an unofficial WhatsApp client. That breaks WhatsApp's terms, and WhatsApp can ban the whole number, not only the link. The risk is low for a few messages to your groups, but not zero. Decide before linking your main number.

The install wizard links a new number only after you type `y`; `walkie link` only after a typed `y`, or with `--accept-risk`. `walkie link <phone>` without the flag prints the warning, saves nothing and exits 3.

## Know the limits

These are walkie's policy, not WhatsApp's. walkie sends only to groups it made.

| Limit | Value |
|---|---|
| Sends | 120 an hour, 20 a minute, 30 an hour to one group |
| Group creates | 6 an hour, 20 a day |
| After WhatsApp refuses a create | Blocked 30 minutes, 2 hours after a second refusal in a row, then 24 hours |

Set the send limits with `per_hour=`, `per_minute=` and `per_group_hour=` lines in `~/.local/state/walkie/config`. The refusal count resets 7 days after the last refusal. After a block you may try one create by hand; nothing retries.

## Recover from a refused link

If WhatsApp refuses the link, the daemon turns itself off like `walkie daemon off`, saves the reason, sends one push and stays off until you act.

| State | Cause | Fix |
|---|---|---|
| Replaced | Another walkie took the link | Run `walkie daemon on` on the computer that should keep it |
| Banned | WhatsApp banned the account for a while | `walkie daemon on` refuses and names the end time; with none given, walkie waits 1 hour |
| Outdated | WhatsApp no longer takes this walkie | Run `walkie update`, then `walkie daemon on` |

## Name a session group

A new group is `#<n> <word>`, like `#9 lucida`. With no word it keeps `Session <n>`.

At start, at a resume in a new pane and after `/new`, the pane, tab and harness session take the group name. Once the pane is idle, walkie types `/rename <name>` (`/name <name>` in pi). OpenCode, and any other agent walkie does not know by name, keep their own name.

To pick a name, send `/rename <name>` in the group: 1 to 24 letters, digits, spaces or dashes, not one another session holds. `/rename` alone picks a new word. The name survives `/new`, resume and attach.

## Move a session into a phone group

In a group you made on the phone, while it waits for an agent, reply `attach #<n>`, `attach <n>` or `attach <word>`. A session with a name you typed attaches by number only. walkie refuses, saying why, if the session is gone, busy with an order, on hold or holding something to send. The new group gets the name, icon and pin; the old one hears where it went.

attach never makes a group; `attach #<n>` again finishes a failed step. While WhatsApp blocks new groups, run `walkie attach <n> --group "<name>"` in a terminal; it takes only a group the account made and no session uses.

## Start an agent from a new phone group

A group you make on the phone inside a project's community gets its own agent. walkie renames it `Creating…`; the description or a reply picks harness and terminal (like `claude rex`); then it becomes `#<n> <word>`.

## Read the intro pin

The daemon pins the intro once and never edits it: an edit pulls the phone chat up, a delete leaves a "This message was deleted" mark.

A session with no workspace pins `[<tag>] <project>`, where the tag names the terminal or app it runs in, then `- *Session ID:* #<n>`, `- *Coding Agent:*`, `- *Runs in:*`, `- *Repository:*`, `- *Dir:*`, `- *Branch:*` and `- *Model:*`, then `Reply here to give orders.` and ``Send `?` for status, `/resume` to wake a paused session, or `/help` for every command.`` A worker group has no Coding Agent bullet and says `- *Workspace:*` for `- *Repository:*`. A dispatcher's intro goes in the Announcement: its first line is `[<tag>] dispatcher #<n>`, it says `- *Workspace:*`, and it has no Coding Agent or Branch bullet.

The project is the main Git repository's folder name, never a branch; outside Git, the caller's folder name, or `session`. Model is the one `--model` named, else the OpenCode session's own model, else `unknown`. The pin shows the model alone and drops any effort after ` · `.

## Read the progress reactions

walkie reacts on your order: 💭 when the agent gets it, then ✅ when the agent finishes, ❓ when it asks you something and ⚠️ when the turn failed or stopped.

## Recover from a lost connection

If the daemon is down, sends fail. The watcher retries after 1 second, backing off to 60 seconds, and pushes once after 2 minutes. The back-online message goes out only after that push.

A dropped WhatsApp link starts no retry and no 2-minute push. The watcher keeps waiting while the daemon pushes a fresh pairing code (see [Install](install.md)); enter it and the watcher picks up. The agent's one send attempt pushes a loss notice.

After `walkie daemon off` no loss notice goes out. `WATCHER ERROR` marks a problem a retry cannot fix.
