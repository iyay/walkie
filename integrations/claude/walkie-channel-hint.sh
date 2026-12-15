#!/bin/sh
# Claude Code UserPromptSubmit hook.
#
# When a background job ends, Claude Code sends the session a prompt made of a task
# notification. That prompt did not come from the user, so it can lose the WhatsApp channel.
# This hook tells the agent to answer on WhatsApp again, but only when the session has a
# group, is not paused or idle, and the daemon is on. Any doubt (bad hook input, no matching
# session, a typed prompt) prints nothing, because a broken hint must never get in the way of a prompt.
#
# Install it in .claude/settings.json under hooks.UserPromptSubmit, with command: walkie-channel-hint.sh
exec walkie channel-hint
