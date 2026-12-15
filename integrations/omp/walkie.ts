// walkie for omp.
//
// This extension owns the watcher so the agent never has to restart it. The agent used to run
// `walkie watch <n>` as a job, which ends after every batch, and agents forget to start it
// again. Here the extension runs the watcher as a child process and starts it again itself.
// walkie still owns the WhatsApp side and the queue; this file only moves text between them.
//
// Install it as ~/.omp/agent/extensions/walkie.ts.
import { spawn, type ChildProcess } from "node:child_process"

// The shape of a finished `walkie watch` child, as far as the ending table cares.
export type Ending = { code: number | null; signal: string | null; stdout: string; stderr: string }

// What to do about one ending.
//   deliver: text to hand to the agent ("" means nothing)
//   accept:  reply ids to confirm with `walkie replies <n> accepted <id>` after the hand-in
//   show:    ids of earlier replies the agent never confirmed; their text is read and handed in too
//   next:    "now" starts the child again at once, "bindcheck" waits for the next bind check,
//            "backoff" starts it again after a growing wait
export type Action = { deliver: string; accept: string[]; show: string[]; next: "now" | "bindcheck" | "backoff" }

// Every kind the watcher prints, so each item is confirmed after it is handed in. A PEER item
// is another agent's message, and it is confirmed like the rest: a batch keeps coming back
// until every item in it is confirmed, so leaving one out repeats it forever. An ORDER-VIA item
// is the user's order that another session handed on, and it is confirmed the same way. ORDER
// never grabs an ORDER-VIA line, because each kind must be followed by " |" right away, and
// "ORDER-VIA |" has "-VIA" there instead. Its note line starts with other words, so it never
// adds an id. A PEER-FYI item is a peer message that is only news; it is confirmed the same way.
const ITEM_LINE = /^(?:ORDER-VIA|ORDER|REACTION|STATUS|REFERENCE|PEER-FYI|PEER) \| (\S+) \|/
const UNCERTAIN_LINE = /^(\S+) is uncertain; resolve it with walkie replies \d+ accepted\|retry \S+$/
const CONFIRM_LINE = "confirm each reply once"
// The watcher prints a short quote of an uncertain reply on the line after it. The extension
// reads the full text with `walkie replies show`, so this line is noise and never holds an id.
const SAID_LINE = "  said: "
// Another process holds that item's claim. The line is noise for the agent, and the item shows
// up again once the claim is let go.
const CLAIMED_LINE = /^\S+ is being handed over elsewhere$/

// Errors that mean "nothing to watch right now". The next bind check decides again, so
// starting the child over at once would only fail the same way.
const NOT_WATCHABLE = [/is paused/, /has no group/, /walkie daemon is off/, /does not exist/, /already has a watcher/]

// decideEnding is the whole ending table in one place: output and exit code in, action out.
export function decideEnding(end: Ending): Action {
	const keep: string[] = []
	const accept: string[] = []
	const show: string[] = []
	let stopped = false
	for (const line of end.stdout.split("\n")) {
		// The extension confirms replies itself, so the agent must not be told to.
		if (line.startsWith(CONFIRM_LINE)) continue
		if (line.startsWith(SAID_LINE)) continue
		const uncertain = UNCERTAIN_LINE.exec(line)
		if (uncertain) {
			// The line only names the reply. Its text comes from `walkie replies show`.
			show.push(uncertain[1])
			accept.push(uncertain[1])
			continue
		}
		const item = ITEM_LINE.exec(line)
		if (item) accept.push(item[1])
		if (line.startsWith("WATCHER STOPPED")) stopped = true
		keep.push(line)
	}
	const deliver = keep.join("\n").trim()
	// Only claim lines: nothing to hand in, and an instant restart would meet the same claim again.
	const onlyClaimed = deliver !== "" && deliver.split("\n").every((line) => CLAIMED_LINE.test(line.trim()))
	if (onlyClaimed && show.length === 0) return { deliver: "", accept, show, next: "backoff" }
	// A stop ends the watcher for good. A resume starts it again through the next bind check.
	if (stopped) return { deliver, accept, show, next: "bindcheck" }
	if (deliver || show.length > 0) return { deliver, accept, show, next: "now" }
	if (NOT_WATCHABLE.some((re) => re.test(end.stderr))) return { deliver, accept, show, next: "bindcheck" }
	// Any other exit, a crash or a signal: try again later, so a broken walkie cannot spin the CPU.
	return { deliver, accept, show, next: "backoff" }
}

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

// Seams a test can replace: the wait, so a test never sleeps for real, and how long a /new
// report may take, so a test of a hanging walkie stays fast.
export type Deps = { sleep?: (ms: number) => Promise<void>; newSessionTimeoutMs?: number }

// first is the command the first child runs instead of watch: resume, for a recovered session.
type Run = { sessionId: string; n: string; alive: boolean; proc?: ChildProcess; ctx: any; first?: string[] }

// new-session may wait up to 2 s for the old watcher to let go of its lock, so it gets more time
// than the ask guard. Past that omp goes on: a stuck walkie must never stop it.
const NEW_SESSION_TIMEOUT_MS = 5_000

const FIRST_WAIT_MS = 1_000
const LAST_WAIT_MS = 60_000

// exec runs walkie to the end and returns what it printed. A command that cannot start looks
// like a crash with no output, so the caller treats it as one.
function exec(args: string[], onStart?: (proc: ChildProcess) => void, input?: string, timeoutMs = 0): Promise<Ending> {
	return new Promise((resolve) => {
		let stdout = ""
		let stderr = ""
		const proc = spawn("walkie", args, { stdio: [input === undefined ? "ignore" : "pipe", "pipe", "pipe"] })
		onStart?.(proc)
		// A command that may never answer must not hold its caller for the rest of the turn.
		const timer = timeoutMs > 0 ? setTimeout(() => proc.kill("SIGKILL"), timeoutMs) : undefined
		const done = (end: Ending) => {
			clearTimeout(timer)
			resolve(end)
		}
		if (input !== undefined) {
			// walkie may exit before it reads all of stdin. That breaks the pipe, which must not crash omp.
			proc.stdin!.on("error", () => {})
			proc.stdin!.end(input)
		}
		proc.stdout!.on("data", (d) => (stdout += d))
		proc.stderr!.on("data", (d) => (stderr += d))
		proc.on("error", () => done({ code: null, signal: null, stdout, stderr }))
		proc.on("close", (code, signal) => done({ code, signal, stdout, stderr }))
	})
}

// The ask tool opens a dialog in this pane, and while a watcher runs the user is on WhatsApp.
// So the question is refused with the command that asks it there, the rule the Claude hook
// uses. Every doubt lets the question through: a broken guard must never stop the user being
// asked. The timeout keeps a broken walkie from holding the tool for the rest of the turn.
const GUARD_TIMEOUT_MS = 2_000

async function guardAsk(ctx: any) {
	if (ctx?.agent?.kind !== "main") return
	const id = ctx?.sessionManager?.getSessionId?.()
	if (!id) return
	const out = await exec(["ask-guard"], undefined, JSON.stringify({ session_id: id }), GUARD_TIMEOUT_MS)
	if (out.code !== 0) return
	let answer: any
	try {
		answer = JSON.parse(out.stdout)
	} catch {
		return
	}
	const hook = answer?.hookSpecificOutput
	if (hook?.permissionDecision !== "deny") return
	const reason = typeof hook.permissionDecisionReason === "string" ? hook.permissionDecisionReason : ""
	if (reason) return { block: true, reason }
	return { block: true, reason: "The user is on WhatsApp for this session. Ask there with walkie send --ask." }
}

export function createExtension(deps: Deps = {}) {
	const sleep = deps.sleep ?? ((ms: number) => new Promise<void>((r) => setTimeout(r, ms)))

	return function (pi: any) {
		let current: Run | undefined

		function handIn(run: Run, text: string) {
			if (!text) return
			// While the agent works, a new prompt must queue behind it. While idle, the call starts a turn.
			if (run.ctx.isIdle()) pi.sendUserMessage(text)
			else pi.sendUserMessage(text, { deliverAs: "followUp" })
		}

		// replyText reads one earlier reply back from walkie. The record is JSON with a text field.
		// Null means walkie failed or the record has no text, so nothing can be handed in.
		async function replyText(n: string, id: string): Promise<string | null> {
			const out = await exec(["replies", n, "show", id])
			if (out.code !== 0) return null
			try {
				const text = JSON.parse(out.stdout).text
				return typeof text === "string" && text !== "" ? text : null
			} catch {
				return null
			}
		}

		function stop(run: Run) {
			run.alive = false
			run.proc?.kill()
		}

		async function supervise(run: Run) {
			let wait = FIRST_WAIT_MS
			// Whatever ends this loop, a throw included, the run must let go of `current`. If it stayed,
			// every later bind check would return early and the session would go unwatched.
			try {
				while (run.alive) {
					// --no-batch: the extension confirms each reply itself after it hands it in, so the
					// binary must never take a printed batch as read for it.
					const args = run.first ?? ["watch", run.n, "--no-batch"]
					run.first = undefined
					const end = await exec(args, (p) => (run.proc = p))
					if (!run.alive) return
					const act = decideEnding(end)
					handIn(run, act.deliver)
					// A failed read or confirm must not restart at once: the child would print the same
					// reply again and the loop would spin. It waits like any other failure.
					let failed = false
					for (const id of act.show) {
						const text = await replyText(run.n, id)
						if (text === null) failed = true
						else handIn(run, text)
					}
					for (const id of act.accept) {
						if ((await exec(["replies", run.n, "accepted", id])).code !== 0) failed = true
					}
					if (failed && act.next === "now") act.next = "backoff"
					if (act.next === "backoff") {
						await sleep(wait)
						wait = Math.min(wait * 2, LAST_WAIT_MS)
					} else {
						wait = FIRST_WAIT_MS
					}
					if (act.next === "bindcheck") break
				}
			} finally {
				if (current === run) current = undefined
			}
		}

		async function bind(ctx: any) {
			// A subagent shares the process but is not the conversation the user talks to.
			if (ctx.agent?.kind !== "main") return
			const id = ctx.sessionManager.getSessionId()
			if (!id) return
			// /new, /fork and /resume change the id. The old child belongs to the old conversation,
			// so it must not hand its replies to this one.
			if (current && current.sessionId !== id) {
				stop(current)
				current = undefined
			}
			// Keep the newest ctx, so isIdle() answers for now and not for the first event.
			if (current) current.ctx = ctx
			const out = await exec(["watch-target", "--harness-id", id])
			// A recovery reopened this conversation after a restart. walkie answers "resume <n>",
			// since only resume clears a pause; it then runs the watcher like watch does.
			const resume = /^resume (\d+)$/.exec(out.stdout.trim())
			const n = resume ? resume[1] : out.stdout.trim()
			if (!/^\d+$/.test(n) || current) return
			const first = resume ? ["resume", n, "--harness", "OMP", "--harness-id", id] : undefined
			current = { sessionId: id, n, alive: true, ctx, first }
			// A throw already cleared `current` in supervise. An unconfirmed item is handed in again
			// by the next child, so nothing is lost; here the error only must not escape unhandled.
			supervise(current).catch(() => {})
		}

		const check = (_event: unknown, ctx: any) => bind(ctx)
		pi.on("session_start", check)
		// After /new the session has a new id. walkie must move the group to it first, or the bind
		// below finds no session for the new id and the group goes quiet. Its answer is not needed.
		pi.on("session_switch", async (event: any, ctx: any) => {
			const id = ctx?.sessionManager?.getSessionId?.()
			if (event?.reason === "new" && ctx?.agent?.kind === "main" && id) {
				await exec(["new-session"], undefined, JSON.stringify({ session_id: id }), deps.newSessionTimeoutMs ?? NEW_SESSION_TIMEOUT_MS)
			}
			await bind(ctx)
		})
		pi.on("turn_end", check)
		// A question must not wait in a pane nobody looks at. walkie answers whether this session
		// is watched, so the rule stays in one place and the guard fails open on every doubt.
		pi.on("tool_call", (event: any, ctx: any) => {
			if (event?.toolName !== "ask") return
			return guardAsk(ctx)
		})
		// omp lets no extension answer a tool approval, so the user away from the terminal only
		// hears that one waits. The first line names no tool: it is the public push.
		pi.on("tool_approval_requested", (event: any, ctx: any) => {
			const run = current
			if (!run?.alive || ctx?.agent?.kind !== "main") return
			const tool = String(event?.toolName ?? "").replace(/\s+/g, " ").trim().slice(0, 100)
			exec(["send", run.n, "--keep-thinking", "--ask", `A tool waits for your permission in the terminal.\n\n- Tool: ${tool}`]).catch(() => {})
		})
		// Tell walkie how a turn ended, so it can say so on WhatsApp. This never waits for walkie and
		// never throws: a slow or broken walkie must not hold up the turn.
		function reportHarness(ctx: any, status: "failed" | "ok", error?: { kind: string; text: string }) {
			try {
				if (ctx?.agent?.kind !== "main") return
				const id = ctx.sessionManager.getSessionId()
				if (!id) return
				exec(["harness-event", "--harness", "omp", status], undefined, JSON.stringify({ id, ...error })).catch(() => {})
			} catch {}
		}
		const failed = (ctx: any, text: unknown) => {
			const message = typeof text === "string" ? text : ""
			reportHarness(ctx, "failed", { kind: kindOf(message), text: message.slice(0, MAX_ERROR_TEXT) })
		}
		// A retry run that gave up. A good run is reported by its turn_end.
		pi.on("auto_retry_end", (event: any, ctx: any) => {
			if (event?.success === false) failed(ctx, event.finalError)
		})
		// An error that is not retryable, such as a bad key, never starts a retry run, so only
		// turn_end tells about it. A turn that retried and then failed is reported twice; that is fine.
		pi.on("turn_end", (event: any, ctx: any) => {
			if (event?.message?.stopReason === "error") failed(ctx, event.message.errorMessage)
			else reportHarness(ctx, "ok")
		})
		pi.on("session_shutdown", () => {
			if (!current) return
			stop(current)
			current = undefined
		})
	}
}

export default createExtension()
