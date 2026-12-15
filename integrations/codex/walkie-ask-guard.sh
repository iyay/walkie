#!/bin/sh
# Codex hook for the agent's own question tool.
#
# While this session's WhatsApp watcher runs, the user is away from the terminal, so a
# question here would wait unseen: walkie refuses it and says to ask on WhatsApp instead.
# Any doubt (bad hook input, no state, no live watcher) lets the question through, because a
# broken guard must never stop the user from being asked.
#
# Wire it into the Codex hook configuration with command: walkie-ask-guard.sh
exec walkie ask-guard
