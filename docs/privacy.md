# Privacy and usage counts

What walkie reads, stores and sends, and what it counts.

## Know what walkie reads and stores

- It reads and sends only in groups it made. Other chats' messages are dropped in memory, never written to disk.
- Only your own account's messages and reactions reach a session. Anyone else is ignored, never saved or downloaded.
- Voice notes are transcribed on your Mac by the macOS Speech framework.
- Keep the whole state folder private: `meow.db` is a login to your account. The folder also holds your message text (`inbox.jsonl`, `queue.jsonl`, `delivered-orders.jsonl`) and attachments (`media/`) as separate files.

- After `walkie shell on`, the output of a `!<command>` goes to the WhatsApp group as it is, secrets too. The command and its output wait in the state folder until the reply is sent, and are deleted then, also when it cannot be sent. No agent, log or usage count gets them.

## Keep pushes private

An ntfy topic is public: anyone who knows its name reads the pushes. A push shows the session number, project folder and first line of the message; the agent keeps client names and secrets out of it and the lines after. The push carries the group's invite link, so topic readers get it. Joining needs admin approval, but the link may still show the group's details, including the creating account's number.

## Control usage counts

A release build, beta or stable, sends anonymous daily usage counts to the maintainer. It is on by default; walkie tells you once, on stderr and in the first WhatsApp tip. Counts go to the maintainer's collector on Cloudflare. It keeps no IP address, its request logs are off, and it holds one row per install per day.

- Sent daily: a random install ID, the date, walkie version, OS and CPU, sessions started per harness, runs per command, how often each known error happened (by name), groups created, parked and reused, and rate-limited creates. Unknown names go out as `other`.
- Never sent: message text, group names, chat IDs, phone numbers, file names, paths, host or user names, feedback.

`walkie telemetry status` prints the exact data that would be sent; `off` stops counting and deletes the install ID and unsent days; `on` restarts with a new ID. `DO_NOT_TRACK=1` or `WALKIE_TELEMETRY=0` turns it off for one shell. The daemon sends, so set it where the daemon starts, or run `walkie telemetry off`. A build without `WALKIE_TELEMETRY_ENDPOINT` counts and sends nothing.
