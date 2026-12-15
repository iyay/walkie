#!/bin/sh
# Codex PermissionRequest hook.
#
# While this session's WhatsApp watcher runs, the user is away from the terminal, so walkie
# asks the approval on WhatsApp and waits up to 10 minutes for a swipe-reply of allow or deny.
# Any doubt, or no answer, prints nothing, and Codex shows its normal approval prompt.
#
# Install it in .codex/hooks.json under hooks.PermissionRequest, with timeout 660, then trust
# it in /hooks.
exec walkie permission-guard
