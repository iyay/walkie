#!/bin/sh
# Claude Code Stop hook.
#
# While a walkie session should be watched and no watcher runs, this blocks the end of the
# turn once and says how to start the watcher. It also blocks once while the agent read an
# order and never closed it, and says to send the last message with --done, so that message
# quotes the order. Any doubt (bad hook input, no matching session, an order not read yet)
# lets the stop through, because a broken guard must never trap the agent in a turn.
#
# Install it in .claude/settings.json under hooks.Stop, with command: walkie-watch-guard.sh
exec walkie watch-guard
