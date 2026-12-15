# Feedback

How to send feedback to the maintainer.

## Send feedback

Send `/feedback <your thoughts>` in your session group. A release build, beta or stable, needs no setup. A build you made from source has no collector, so it sends no feedback.

Only your text, the version and the harness go to the maintainer's private collector. Conversations and files stay out, no login is needed and the agent never gets feedback as a task.

## Check a delivery

`walkie feedback status` prints `Feedback source: <name>`, then `<id> <state>` per delivery: `pending` (waiting to send), `sent` (saved after a verified collector receipt) or `failed`. `Feedback source: none` means this build has no collector, or your own feedback settings cannot be read. `walkie feedback retry <id>` resends a failed one.

## Expect an invitation

After a completed phone task, an agent may invite feedback in your language, at most once every seven days per linked account on this installation, at most one invitation or tip per task, and only after the answer is confirmed delivered.
