# <img src="site/assets/walkie-banner.jpg" alt="walkie" width="480">

walkie gives each of your coding agent sessions its own WhatsApp group, so you can follow it and answer it from your phone.

[![CI](https://github.com/iyay/walkie/actions/workflows/walkie.yml/badge.svg)](https://github.com/iyay/walkie/actions/workflows/walkie.yml)
[![License: GPL-3.0](https://img.shields.io/badge/license-GPL--3.0-blue)](LICENSE)
![Status: beta](https://img.shields.io/badge/status-beta-orange)

## What it does

- Each session gets a number from 1 to 99 and its own WhatsApp group. The agent sends results, blockers and questions there, and each message starts with the harness name.
- Your reply reaches the session as if you had typed it in the terminal.
- It works with Claude Code, Codex, OpenCode, omp and pi, and several sessions can run at once.
- While you are away, a Claude Code, Codex, OpenCode or omp permission prompt comes to WhatsApp for you to answer.
- Voice notes become text on your Mac. Photos and documents reach the agent.
- A message you schedule in WhatsApp reaches the agent at its time.
- The daemon talks to WhatsApp, so it works with the Mac locked and needs no desktop app.

walkie is not an agent. It is a channel into the session you already run.

## Quick start

```sh
curl -fsSL https://iyay.github.io/walkie/install.sh | sh
```

Then run your harness's start command (next section). In Claude Code:

```text
/walkie start
```

walkie makes the session's group. Send a message there to check it reaches the agent.

## Where it runs

| Harness | Start command |
| --- | --- |
| Claude Code | `/walkie start` |
| Codex | `$walkie start` |
| OpenCode | `/walkie` |
| omp | `/skill:walkie start` |
| pi | `/skill:walkie start` |

It runs on macOS 13 or newer (Apple silicon only) and Linux (arm64 and amd64). Voice notes become text on macOS only, with `ffmpeg`. Go is only for developing walkie.

Run each harness in its yolo mode: `claude --dangerously-skip-permissions`, `codex --yolo`, `omp --yolo`, `opencode --yolo`. pi has none. Codex needs it: its default sandbox blocks walkie. In yolo mode the agent runs commands and edits files without asking, so start it only in a folder you trust.

Run the harness in tmux or Rex. Ghostty (macOS only) and Herdr open agent tabs too, but `/exit`, `/steer`, `/takeover` and `/compact` need a tmux or Rex pane.

## Install

walkie is in beta. The Quick start line picks the build for this computer, checks its digest and starts `walkie install`. The wizard asks which coding agents you use and whether to link a WhatsApp number now. Only a typed `y` links a number. To link one later, run walkie link. Phone alerts stay off until you turn them on with walkie alert.

[Install and setup](docs/install.md) covers the manual install, requirements, WhatsApp linking, phone alerts, Speech Recognition and updates.

## Commands

- `walkie ls` lists your sessions.
- `walkie stop <n>` pauses session n, and `walkie resume <n>` wakes it.
- `walkie close <n>` ends a session for good.
- The doctor command names what is wrong and its fix.

[Commands](docs/commands.md) lists every command and every word to send in a group.

## Documentation

- [Install and setup](docs/install.md)
- [Daily use](docs/usage.md)
- [Permission prompts](docs/permissions.md)
- [Hooks](docs/hooks.md)
- [The daemon](docs/daemon.md)
- [Group icons](docs/group-icons.md)
- [Privacy and usage counts](docs/privacy.md)
- [Feedback](docs/feedback.md)

Harness notes are in `references/` and `integrations/`.

## Contributing

Issues are welcome. Pull requests are not accepted yet. [CONTRIBUTING.md](CONTRIBUTING.md) says how to build walkie and run its tests, which never touch your real chat.

## License

walkie is licensed under the GNU General Public License v3.0. See [LICENSE](LICENSE).
