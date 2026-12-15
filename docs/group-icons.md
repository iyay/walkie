# Group icons

The pictures on session groups and communities, and where each file came from.

## Session group pictures

A new session group shows its harness's mark, a frosted light gray glass shape bundled in the binary as a transparent PNG. walkie centers it on a dark colour in a 640×640 JPEG, WhatsApp's minimum size. The session number picks the colour from a palette of 8, so up to 8 sessions in a row never share one.

The icon is set when the group is made; a group that refuses it warns and works on. A harness with no icon gets the glass W on black. Changing the dispatcher harness moves that icon to the new one. A dispatcher's Announcement is left alone.

## Community pictures

A new community gets walkie's logo, a frosted glass W, on a palette colour picked from its workspace name.

## Session group states

A group shows the W on black while it is `Creating…`, and the dimmed W once parked. A group taken from the free ones keeps the dimmed W until its harness icon is set.

## Dim idle pictures

Once a minute the daemon checks each workspace and session group. With no running watcher for 1 minute (a session paused by `/stop` or the idle pause counts), the picture dims to half brightness; it brightens when a watcher starts. `walkie daemon off` dims every bright picture first.

## Check a file's source

From the walkie folder, the marks are in `meow/internal/harnessrt/assets/harness/` and the W is `meow/internal/chatgroups/assets/walkie/logo.png`. The three SVGs are rendered with `rsvg-convert`.

| File | Source |
|---|---|
| `claude.png` | Claude Code SVG logo |
| `codex.png` | black OpenAI Blossom SVG |
| `opencode.png` | OpenCode square logo SVG (light theme, dark fill) |
| `omp.png`, `pi.png` | omp's Discord server icon and pi's profile picture on X, edge background (and pi's grid dots) made transparent, then cropped |
| `logo.png` | walkie logo JPEG, resampled to 640, black made transparent |

Each mark belongs to its project and is used here only to label that project's own agent.
