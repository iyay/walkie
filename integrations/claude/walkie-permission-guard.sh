#!/bin/sh
# Claude Code PermissionRequest hook.
#
# While this session's WhatsApp watcher runs, the user is away from the terminal, so walkie
# asks the permission prompt on WhatsApp and waits up to 10 minutes for a swipe-reply of
# allow or deny. Any doubt, or no answer, prints nothing, and the normal prompt stays.
#
# Install it in .claude/settings.json under hooks.PermissionRequest, with timeout 660 and
# command: walkie-permission-guard.sh
exec walkie permission-guard
