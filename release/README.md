# Installing walkie

walkie ships as one prebuilt archive for macOS on arm64, and for Linux on arm64 and amd64.
You need no Go and no compiler. walkie does not run on Intel Macs yet.

## Supported machines

| Target | Needs |
| --- | --- |
| `darwin/arm64` | macOS 13 or newer |
| `linux/arm64`, `linux/amd64` | glibc 2.17 or newer |

Voice notes are optional. They need `ffmpeg`, and on macOS the Speech Recognition permission.

## Install

Run this line in a terminal. It downloads the latest release for your machine, checks it and
starts the wizard:

```sh
curl -fsSL https://iyay.github.io/walkie/install.sh | sh
```

The wizard has three short steps. It shows the `PATH` line to add and never edits a startup
file on its own. `walkie install --custom` asks about layout, dispatcher, phone alerts and the
rest. Link WhatsApp when the wizard asks: type `y`, or press Enter to skip and run
`walkie link` later.

To install by hand instead:

1. Download `walkie_<version>_<os>_<arch>.tar.gz` and its `.sha256` file from
   `https://github.com/iyay/walkie/releases/latest`.
2. Check the archive against the `.sha256` file:
   `shasum -a 256 -c walkie_<version>_<os>_<arch>.tar.gz.sha256`
3. Extract it in a folder of its own:
   `mkdir walkie-app && tar -xzf walkie_<version>_<os>_<arch>.tar.gz -C walkie-app`
4. Run the installer from the download folder, and follow the wizard as above:
   `./walkie-app/walkie install --bundle walkie_<version>_<os>_<arch>.tar.gz`

`walkie update` fetches the newest release, checks its digest and swaps the whole version in
one step. The previous version stays on disk for recovery.

## What is in a release

- `walkie`: the application (daemon, commands and installer).
- `SKILL.md` and `references/`: the skill your agents read.
- `integrations/`: the harness plugins, extensions and hooks.
- `helpers/` (macOS): `walkie-transcribe` and `post-return`.
- `manifest.json`: version, target and optional features.

A release never holds your state or your credentials.

## Stable releases

Stable releases are GitHub Releases of this repository: three archives, one for each
target, and a `.sha256` file for each.
