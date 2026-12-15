# Install and setup

How to install walkie, link WhatsApp, set up phone alerts and update.

## Requirements

- macOS 13 or newer on arm64, or Linux on arm64 or amd64. Intel Macs are not supported.
- Claude Code, omp, pi, Codex or OpenCode, without a sandbox. Start Codex as `codex --yolo` (or `--sandbox danger-full-access`): its default sandbox blocks sending and `codex queue`.
- A terminal: tmux or Rex. Ghostty (macOS only) and Herdr open agent tabs too, but `/exit`, `/steer`, `/takeover` and `/compact` need a tmux or Rex pane.
- On macOS, `ffmpeg` for voice notes: `brew install ffmpeg`. Linux has no built-in voice note text.
- A computer that stays awake; a locked screen is fine.

## Install walkie

Run this line in a terminal. It downloads the latest release for your machine, checks it and starts the wizard:

```sh
curl -fsSL https://iyay.github.io/walkie/install.sh | sh
```

1. Run the line above and answer the wizard.
2. Link WhatsApp if the wizard deferred it.
3. Open an agent and run its start command: `$walkie start` in Codex, `/walkie start` in Claude Code, `/skill:walkie start` in omp or pi, or the `/walkie` command of the OpenCode plugin. Send one message in its new group to check delivery.

### Install by hand

Use this when you do not want to pipe a script into `sh`.

1. Download `walkie_<version>_<os>_<arch>.tar.gz` and its `.sha256` file from the [Releases page](https://github.com/iyay/walkie/releases/latest). In the download folder, check the archive: `shasum -a 256 -c walkie_<version>_<os>_<arch>.tar.gz.sha256` (on Linux, `sha256sum -c` takes the same file).
2. Extract the archive in a folder of its own: `mkdir walkie-app && tar -xzf walkie_<version>_<os>_<arch>.tar.gz -C walkie-app`.
3. Run the installer from the download folder: `./walkie-app/walkie install --bundle walkie_<version>_<os>_<arch>.tar.gz`.
4. Then follow steps 2 and 3 above.

The wizard asks which agents to set up, whether to link a WhatsApp number now (only a typed `y` does) and for a yes at the review. A first install uses the By project layout with no dispatcher, keeps the computer awake while a session is watched and leaves phone alerts for later.

`walkie install --custom` asks every question, the lid setting included.

- **Layout.** Simple keeps every session group in one "Walkie" community. By project gives each Git repository its own.
- **Dispatcher.** In By project a dispatcher agent is optional. Yes asks which harness coordinates. No saves `none`: no background agent.

The review lists each setting, its state and the command that changes it, and says whether voice notes work here.

The wizard never overwrites files it did not write. Codex, omp, pi and OpenCode share `~/.agents/skills/walkie`; Claude Code uses `~/.claude/skills/walkie`.

## Link WhatsApp

1. Run `walkie link`. It asks for the number (country code and digits only, with no `+` or spaces), shows the ban risk (see [The daemon](daemon.md)) and links only when you type `y`. Agents and scripts run `walkie link <phone> --accept-risk` after the person has read the risk.
2. Enter the pairing code in WhatsApp > Linked devices > Link with phone number.
3. Run `walkie link <phone>` again to finish the community. In By project this only confirms the link. A pairing code alone is not a link.

## Keep the computer awake

`walkie sleep on|off` keeps the computer awake while a session is watched. `walkie login on|off` starts the daemon at login.

`walkie sleep lid on` also keeps the computer awake with the lid closed. It works only on macOS, together with `walkie sleep on`, while a session is watched and the computer is on the charger. It installs a sudoers rule that allows only `pmset -a disablesleep 0` and `1`; sudo asks for a password once. On battery the computer sleeps again: walkie checks power every 5 minutes and pushes before it lets go. `walkie sleep lid off` undoes it, as does `sudo pmset -a disablesleep 0` if the daemon dies for good.

## Set up phone alerts

WhatsApp does not ring your phone for messages from your own account, so walkie sends an ntfy push when it needs you. ntfy is optional: without it messages still arrive, but the phone gives no alert.

1. Run `walkie alert` and pick ntfy.sh (recommended) or your own server; `later` defers alerts and `keep` retains existing ones. `walkie install --custom` asks the same, and sending `/walkie topic <name>` to your agent sets a topic too.
2. Subscribe to the topic in the ntfy phone app. With WhatsApp linked, the topic also arrives in your own chat to copy.
3. Confirm the test push.

`walkie alert off` or `/walkie topic off` stops every push. `walkie notification <n> off` stops one session's pushes, except `--notify-emergency`, the two watcher rows at the bottom of the table and the push that says WhatsApp is unavailable.

| Send or event | Pushes |
|---|---|
| `--ask`, `--blocker` | Always |
| `--notify-emergency` | Always, even if the session's pushes are off |
| `--notify` | When the agent's last message in that chat is over five minutes old. Inside that window the `--notify` send is held back, so nothing is sent and nothing pushes. |
| `--done` | Unless an order or reaction reached the session less than 2 minutes ago |
| No flag | After 15 quiet minutes on an open order |
| An open order silent for 30 minutes | Once |
| A watcher that stops on its own or loses the daemon for 2 minutes | Once |
| A watcher idle for almost six hours | Once, 15 minutes before it stops |

A push title is `#<n> <word> • <project>`, so the repository folder name reaches the push server. A random topic is not access control: keep secrets out of previews.

### Use your own ntfy server

Run `walkie server <url> [token]`. It probes the server before saving. When you give a token, every push carries it in an `Authorization: Bearer` header. Point the phone app at the same server and topic. `walkie server off` returns to ntfy.sh. For iOS push from a self-hosted server see [ntfy's configuration](https://docs.ntfy.sh/config/).

## Allow Speech Recognition

Voice notes on macOS need Speech Recognition (System Settings > Privacy & Security) for walkie's helper. `walkie install --custom` asks once after you apply; otherwise macOS asks at the first voice note. Until then a voice note reads `(transcript failed: <reason>)`.

## Update

`walkie update` verifies and switches the version, and keeps the old one for recovery.

## Keep your state private

State lives in `~/.local/state/walkie` (or the folder `WALKIE_STATE` names): your number, topic and WhatsApp login. Do not share it.
