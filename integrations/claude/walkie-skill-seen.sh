#!/bin/sh
# Claude Code PreToolUse hook for the Skill tool.
#
# It notes the name of each skill the agent loads in the walkie session's skills file. The
# next closing answer on WhatsApp ends with a line that names them, so the user can see which
# skills did the work. It never prints and never blocks the tool call.
#
# Install it in .claude/settings.json under hooks.PreToolUse, with matcher Skill and
# command: walkie-skill-seen.sh
exec walkie skill-seen
