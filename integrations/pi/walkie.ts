// walkie for pi.
//
// This extension tells walkie how each turn ended, so walkie can say so on WhatsApp. A failed
// turn runs `walkie harness-event --harness pi failed`, a good one runs `... ok`. It owns no
// watcher and delivers no replies. Its one other job: after a restart, a recovery reopens the
// conversation, and the extension tells the agent to resume its walkie session.
//
// Install it as ~/.pi/agent/extensions/walkie.ts.
import { spawn } from "node:child_process"

const KIND_RULES: Array<[string, RegExp]> = [
	["usage_limit", /usage limit|quota/i],
	["rate_limit", /rate limit|\b429\b/i],
	["auth", /\b40[13]\b|auth|api key|unauthorized/i],
	["server_error", /\b5\d\d\b|overloaded|server error/i],
	["network", /network|connection|timed out|econn|fetch failed/i],
]

// walkie harness-event drops any stdin over 64 KiB, which would lose the whole record. A long
// provider error body is cut to this many characters so the failure is still recorded.
const MAX_ERROR_TEXT = 4096

// kindOf reads the kind of a failure from its error text. The first rule that matches wins, so
// "usage limit" is not mistaken for a plain rate limit. Text that matches nothing is just `error`.
export function kindOf(text: string): string {
	return KIND_RULES.find(([, re]) => re.test(text))?.[0] ?? "error"
}

// run starts walkie, hands it one JSON line on stdin and does not wait for it. A walkie that
// cannot start or dies early must not crash pi, so every error is dropped.
function run(args: string[], input: string) {
	const proc = spawn("walkie", args, { stdio: ["pipe", "ignore", "ignore"] })
	proc.on("error", () => {})
	// walkie may exit before it reads all of stdin. That breaks the pipe, which must not crash pi.
	proc.stdin.on("error", () => {})
	proc.stdin.end(input)
}

// RECOVER_TIMEOUT_MS bounds the one walkie call at session start, so a stuck walkie never holds pi.
const RECOVER_TIMEOUT_MS = 5_000

// output runs walkie to the end and returns what it printed. A walkie that cannot start, fails
// or hangs reads as no answer.
function output(args: string[]): Promise<string> {
	return new Promise((resolve) => {
		let out = ""
		const proc = spawn("walkie", args, { stdio: ["ignore", "pipe", "ignore"] })
		const timer = setTimeout(() => proc.kill("SIGKILL"), RECOVER_TIMEOUT_MS)
		const done = () => {
			clearTimeout(timer)
			resolve(out)
		}
		proc.stdout.on("data", (d) => (out += d))
		proc.on("error", done)
		proc.on("close", done)
	})
}

// recoverText is what the agent hears once walkie proved the recovery of session n.
function recoverText(n: string): string {
	return (
		`walkie restored WhatsApp session #${n} after a restart. Before anything else, run walkie resume ${n} ` +
		`through the background-job facility that returns its output to this conversation; it clears a pause ` +
		`and starts the watcher.`
	)
}

export default function (pi: any) {
	// A recovery sets WALKIE_RECOVER on the pi it opens. Without it nothing is asked, so a normal
	// start stays exactly as before. walkie proves the claim and answers "resume <n>".
	pi.on("session_start", async (_event: any, ctx: any) => {
		try {
			if (!process.env.WALKIE_RECOVER) return
			const id = ctx.sessionManager.getSessionId()
			if (!id) return
			const n = /^resume (\d+)$/.exec((await output(["watch-target", "--harness-id", id])).trim())?.[1]
			if (n) pi.sendUserMessage(recoverText(n))
		} catch {}
	})
	// pi sets `outcome` from the stop reason of the turn's message. An aborted turn is the user
	// pressing Escape, not a failure, so it sends nothing. The handler never throws and never waits:
	// a slow or broken walkie must not hold up the turn.
	pi.on("turn_end", (event: any, ctx: any) => {
		try {
			if (event?.outcome !== "error" && event?.outcome !== "completed") return
			const id = ctx.sessionManager.getSessionId()
			if (!id) return
			if (event.outcome === "completed") return run(["harness-event", "--harness", "pi", "ok"], JSON.stringify({ id }))
			const text = typeof event.message?.errorMessage === "string" ? event.message.errorMessage : ""
			run(["harness-event", "--harness", "pi", "failed"], JSON.stringify({ id, kind: kindOf(text), text: text.slice(0, MAX_ERROR_TEXT) }))
		} catch {}
	})
}
