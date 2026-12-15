#!/bin/sh
# Claude Code SessionStart hook.
#
# When a Claude Code session is resumed and its walkie session should be watched, this tells
# the agent to start the watcher in the background before anything else. /new and /clear start
# a new conversation in the same process (source clear): then the walkie session first moves to
# the new id. A fork (source fork) moves it too, but only when Claude Code's own files show that
# the new id continues the old conversation. It never clears a pause or an idle mark. Any doubt
# (bad hook input, no matching session, another source than resume, clear or fork) prints
# nothing, because a broken hint must never get in the way of a session start.
#
# Install it in .claude/settings.json under hooks.SessionStart, matcher resume|clear|fork, with
# command: walkie-resume-hint.sh
exec walkie resume-hint
