// Tests for the omp walkie extension.
//
// A fake `walkie` script sits first on PATH, and PATH holds nothing else that could hold the
// real binary. So no test can reach the installed walkie, its daemon or its state folder.
// The fake reads its scripted endings from a temp folder and logs every call it gets.
import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync, existsSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { createExtension, decideEnding, kindOf, type Ending } from "./walkie"

const FAKE_WALKIE = `#!/bin/sh
D="$WALKIE_FAKE_DIR"
echo "$*" >> "$D/calls.log"
case "$1" in
  watch-target)
    [ -f "$D/target" ] && cat "$D/target"
    exit 0;;
  watch|resume)
    f=$(ls "$D/q" 2>/dev/null | grep '\\.code$' | head -1)
    if [ -z "$f" ]; then
      # Write to a temp file, then move it in. A test waits for the file to show up and reads it
      # at once, so it must never see the file before the number is in it: an empty read is pid 0.
      echo $$ > "$D/pid.tmp"
      mv "$D/pid.tmp" "$D/pid"
      exec sleep 30
    fi
    b="\${f%.code}"
    [ -f "$D/q/$b.out" ] && cat "$D/q/$b.out"
    [ -f "$D/q/$b.err" ] && cat "$D/q/$b.err" >&2
    code=$(cat "$D/q/$b.code")
    rm -f "$D/q/$b".*
    exit "$code";;
  harness-event)
    if [ -f "$D/event-hangs" ]; then echo $$ > "$D/event-pid.tmp"; mv "$D/event-pid.tmp" "$D/event-pid"; exec sleep 30; fi
    # Exit without reading stdin, as a walkie that dies early would.
    [ -f "$D/event-exits" ] && exit 2
    printf '%s\n' "$(cat)" >> "$D/events.log"
    exit 0;;
  replies)
    if [ "$3" = show ]; then cat "$D/show-$4.json"; [ -f "$D/show-fails" ] && exit 1; fi
    if [ "$3" = accepted ] && [ -f "$D/accepted-fails" ]; then exit 1; fi
    exit 0;;
  new-session)
    cat >> "$D/new-session-in.log"
    echo >> "$D/new-session-in.log"
    if [ -f "$D/new-session-hangs" ]; then exec sleep 30; fi
    [ -f "$D/new-session-fails" ] && exit 1
    exit 0;;
  ask-guard)
    cat >> "$D/ask-guard-in.log"
    if [ -f "$D/ask-guard-hangs" ]; then exec sleep 30; fi
    if [ -f "$D/ask-guard-bad" ]; then echo 'not json'; exit 0; fi
    if [ -f "$D/ask-guard-fails" ]; then echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"Ask on WhatsApp: walkie send 4 --ask"}}'; exit 2; fi
    if [ -f "$D/ask-guard-deny" ]; then echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"Ask on WhatsApp: walkie send 4 --ask"}}'; exit 0; fi
    exit 0;;
esac
exit 0
`

let dir: string
let oldPath: string | undefined
let queued = 0
let shutdowns: Array<() => void> = []

beforeEach(() => {
	dir = mkdtempSync(join(tmpdir(), "walkie-omp-test-"))
	mkdirSync(join(dir, "bin"))
	mkdirSync(join(dir, "q"))
	writeFileSync(join(dir, "bin", "walkie"), FAKE_WALKIE)
	chmodSync(join(dir, "bin", "walkie"), 0o755)
	oldPath = process.env.PATH
	process.env.PATH = `${join(dir, "bin")}:/usr/bin:/bin`
	process.env.WALKIE_FAKE_DIR = dir
	queued = 0
	shutdowns = []
})

afterEach(async () => {
	for (const stop of shutdowns) stop()
	await Bun.sleep(20)
	process.env.PATH = oldPath
	delete process.env.WALKIE_FAKE_DIR
	rmSync(dir, { recursive: true, force: true })
})

// queueEnding scripts what the next `walkie watch` child prints and exits with.
function queueEnding(end: { out?: string; err?: string; code: number }) {
	const name = String(++queued).padStart(3, "0")
	if (end.out !== undefined) writeFileSync(join(dir, "q", `${name}.out`), end.out)
	if (end.err !== undefined) writeFileSync(join(dir, "q", `${name}.err`), end.err)
	writeFileSync(join(dir, "q", `${name}.code`), String(end.code))
}

function calls(): string[] {
	const file = join(dir, "calls.log")
	return existsSync(file) ? readFileSync(file, "utf8").split("\n").filter(Boolean) : []
}

async function until(cond: () => boolean, ms = 4000) {
	const end = Date.now() + ms
	while (!cond()) {
		if (Date.now() > end) throw new Error(`timed out; calls so far: ${JSON.stringify(calls())}`)
		await Bun.sleep(5)
	}
}

// A fake pi and ctx: just enough of the omp extension API for the extension to run.
function setup(opts: { id?: string; kind?: "main" | "sub"; idle?: boolean; holdSleep?: boolean; sendThrowsOnce?: boolean; newSessionTimeoutMs?: number } = {}) {
	const handlers: Record<string, Array<(event: any, ctx: any) => unknown>> = {}
	const sent: Array<{ content: string; options?: any }> = []
	const sleeps: number[] = []
	const state = { id: opts.id ?? "sess-1", idle: opts.idle ?? true, throws: 0 }
	let throwNext = opts.sendThrowsOnce ?? false
	const pi = {
		on: (name: string, fn: (event: any, ctx: any) => unknown) => {
			;(handlers[name] ??= []).push(fn)
		},
		sendUserMessage: (content: string, options?: any) => {
			if (throwNext) {
				throwNext = false
				state.throws++
				throw new Error("send failed")
			}
			sent.push({ content, options })
		},
	}
	const ctx = {
		agent: { kind: opts.kind ?? "main" },
		sessionManager: { getSessionId: () => state.id },
		isIdle: () => state.idle,
	}
	let release: () => void = () => {}
	const gate = new Promise<void>((r) => (release = r))
	createExtension({
		newSessionTimeoutMs: opts.newSessionTimeoutMs,
		sleep: async (ms: number) => {
			sleeps.push(ms)
			if (opts.holdSleep) await gate
		},
	})(pi as any)
	const fire = async (name: string, event: any = {}, withCtx: any = ctx) => {
		for (const fn of handlers[name] ?? []) await fn(event, withCtx)
	}
	// toolCall returns the answers the tool_call handlers give, because they decide the call.
	const toolCall = async (event: any, withCtx: any = ctx) => {
		const out: unknown[] = []
		for (const fn of handlers.tool_call ?? []) out.push(await fn(event, withCtx))
		return out
	}
	shutdowns.push(() => void fire("session_shutdown"))
	return { fire, toolCall, sent, sleeps, state, ctx, release }
}

const watchCalls = () => calls().filter((c) => c.startsWith("watch "))

describe("wiring", () => {
	test("session_start on a bound session starts the watcher, hands items in, confirms each and restarts at once", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		queueEnding({
			out: "ORDER | abc | 10:30 | ship it\n\nconfirm each reply once the agent has it: walkie replies 7 accepted <id>\n",
			code: 0,
		})
		const t = setup()
		await t.fire("session_start")
		await until(() => watchCalls().length >= 2)

		expect(t.sent.map((s) => s.content)).toEqual(["ORDER | abc | 10:30 | ship it"])
		expect(calls().slice(0, 4)).toEqual([
			"watch-target --harness-id sess-1",
			"watch 7 --no-batch",
			"replies 7 accepted abc",
			"watch 7 --no-batch",
		])
		expect(t.sleeps).toEqual([])
	})

	test("a recovered session runs resume for its number first, then the usual watcher", async () => {
		writeFileSync(join(dir, "target"), "resume 7\n")
		queueEnding({ out: "ORDER | abc | 10:30 | ship it\n", code: 0 })
		const t = setup()
		await t.fire("session_start")
		await until(() => watchCalls().length >= 1)

		expect(t.sent.map((s) => s.content)).toEqual(["ORDER | abc | 10:30 | ship it"])
		expect(calls().slice(0, 4)).toEqual([
			"watch-target --harness-id sess-1",
			"resume 7 --harness OMP --harness-id sess-1",
			"replies 7 accepted abc",
			"watch 7 --no-batch",
		])
	})

	test("a busy agent gets the lines as a follow-up; an idle agent gets a plain prompt", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		queueEnding({ out: "ORDER | a1 | 10:30 | one\n", code: 0 })
		const busy = setup({ idle: false })
		await busy.fire("session_start")
		await until(() => busy.sent.length === 1)
		expect(busy.sent[0].options).toEqual({ deliverAs: "followUp" })
		await busy.fire("session_shutdown")

		queueEnding({ out: "ORDER | a2 | 10:31 | two\n", code: 0 })
		const idle = setup({ idle: true })
		await idle.fire("session_start")
		await until(() => idle.sent.length === 1)
		expect(idle.sent[0].options).toBeUndefined()
	})

	test("an unconfirmed earlier reply is read with show, handed in, confirmed and the child restarts", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		writeFileSync(join(dir, "show-src-9.json"), '{"text":"did it land?","state":"uncertain"}')
		queueEnding({ out: "src-9 is uncertain; resolve it with walkie replies 7 accepted|retry src-9\n", code: 0 })
		const t = setup()
		await t.fire("session_start")
		await until(() => watchCalls().length >= 2)

		expect(t.sent.map((s) => s.content)).toEqual(["did it land?"])
		expect(calls().slice(1, 5)).toEqual(["watch 7 --no-batch", "replies 7 show src-9", "replies 7 accepted src-9", "watch 7 --no-batch"])
	})

	test("WATCHER STOPPED is handed in and the child stays down until the next bind check", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		queueEnding({ out: "WATCHER STOPPED\n", code: 0 })
		const t = setup()
		await t.fire("session_start")
		await until(() => t.sent.length === 1)
		await Bun.sleep(100)
		expect(t.sent[0].content).toBe("WATCHER STOPPED")
		expect(watchCalls()).toEqual(["watch 7 --no-batch"])

		// A resume made the session watchable again; the next turn end starts a new child.
		await t.fire("turn_end")
		await until(() => watchCalls().length === 2)
	})

	test("a crash restarts after 1 s doubling to 60 s, and a child that hands items over resets the wait", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		for (let i = 0; i < 8; i++) queueEnding({ err: "WATCHER ERROR: lock: busy\n", code: 3 })
		queueEnding({ out: "ORDER | a1 | 10:30 | go\n", code: 0 })
		queueEnding({ err: "WATCHER ERROR: lock: busy\n", code: 3 })
		const t = setup()
		await t.fire("session_start")
		await until(() => watchCalls().length >= 11)
		expect(t.sleeps).toEqual([1000, 2000, 4000, 8000, 16000, 32000, 60000, 60000, 1000])
	})

	test("a failed accepted call backs off instead of restarting at once", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		writeFileSync(join(dir, "accepted-fails"), "")
		queueEnding({ out: "ORDER | a1 | 10:30 | go\n", code: 0 })
		const t = setup()
		await t.fire("session_start")
		await until(() => watchCalls().length >= 2)
		expect(t.sleeps).toEqual([1000])
	})

	test("a show call with unreadable output backs off and hands nothing in", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		queueEnding({ out: "src-9 is uncertain; resolve it with walkie replies 7 accepted|retry src-9\n", code: 0 })
		const t = setup()
		await t.fire("session_start")
		await until(() => watchCalls().length >= 2)
		expect(t.sleeps).toEqual([1000])
		expect(t.sent).toEqual([])
	})

	test("a show call that exits non-zero backs off even when it printed valid JSON", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		writeFileSync(join(dir, "show-src-9.json"), '{"text":"did it land?"}')
		writeFileSync(join(dir, "show-fails"), "")
		queueEnding({ out: "src-9 is uncertain; resolve it with walkie replies 7 accepted|retry src-9\n", code: 0 })
		const t = setup()
		await t.fire("session_start")
		await until(() => watchCalls().length >= 2)
		expect(t.sleeps).toEqual([1000])
		expect(t.sent).toEqual([])
	})

	test("the agent's idle state is read from the newest ctx, not the one from the first event", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		queueEnding({ err: "WATCHER ERROR: lock: busy\n", code: 3 })
		queueEnding({ out: "ORDER | a1 | 10:30 | go\n", code: 0 })
		const t = setup({ holdSleep: true, idle: true })
		await t.fire("session_start")
		await until(() => t.sleeps.length === 1)
		// The agent got busy, and omp handed the next event a new ctx that says so.
		await t.fire("turn_end", {}, { ...t.ctx, isIdle: () => false })
		t.release()
		await until(() => t.sent.length === 1)
		expect(t.sent[0].options).toEqual({ deliverAs: "followUp" })
	})

	test("a second bind check while the child runs does not start a second child", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		const t = setup()
		await t.fire("session_start")
		await until(() => existsSync(join(dir, "pid")))
		await t.fire("turn_end")
		await t.fire("session_switch")
		expect(watchCalls()).toEqual(["watch 7 --no-batch"])
	})

	test("a throw while handing in does not leave the session unwatched: the next bind check starts a child", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		queueEnding({ out: "ORDER | a1 | 10:30 | go\n", code: 0 })
		const t = setup({ sendThrowsOnce: true })
		await t.fire("session_start")
		await until(() => t.state.throws === 1)
		await Bun.sleep(20)
		await t.fire("turn_end")
		await until(() => watchCalls().length === 2)
	})

	test("no number from watch-target means no child", async () => {
		const t = setup()
		await t.fire("session_start")
		await Bun.sleep(50)
		expect(calls()).toEqual(["watch-target --harness-id sess-1"])
	})

	test("a subagent context does nothing at all", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		const t = setup({ kind: "sub" })
		await t.fire("session_start")
		await t.fire("turn_end")
		await Bun.sleep(50)
		expect(calls()).toEqual([])
	})

	test("a missing session id does nothing", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		const t = setup({ id: "" })
		await t.fire("session_start")
		await Bun.sleep(50)
		expect(calls()).toEqual([])
	})

	test("session_shutdown kills the child", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		const t = setup()
		await t.fire("session_start")
		await until(() => existsSync(join(dir, "pid")))
		const pid = Number(readFileSync(join(dir, "pid"), "utf8"))
		await t.fire("session_shutdown")
		await until(() => !alive(pid))
	})

	test("a new session id (such as after /new) stops the old child and starts one for the new id", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		const t = setup()
		await t.fire("session_start")
		await until(() => existsSync(join(dir, "pid")))
		const pid = Number(readFileSync(join(dir, "pid"), "utf8"))
		t.state.id = "sess-2"
		await t.fire("session_switch", { reason: "new" })
		await until(() => !alive(pid))
		await until(() => calls().includes("watch-target --harness-id sess-2"))
		await until(() => watchCalls().length === 2)
	})
})

// A peer item is another agent's message. It is handed over and confirmed like any other, or
// the batch it came in never leaves the queue and the same line comes back forever.
describe("WorkspacePeer", () => {
	test("a PEER item is handed in with its sender, confirmed once, and the child restarts", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		const line = "PEER | peer-3-7 | 10:30 | review the diff before you land"
		queueEnding({ out: `${line}\n`, code: 0 })
		const t = setup()
		await t.fire("session_start")
		await until(() => watchCalls().length >= 2)

		expect(t.sent.map((s) => s.content)).toEqual([line])
		expect(calls().slice(1, 4)).toEqual(["watch 7 --no-batch", "replies 7 accepted peer-3-7", "watch 7 --no-batch"])
		expect(t.sleeps).toEqual([])
	})

	test("a batch holding an order and a peer item confirms both, and a failed confirm backs off", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		writeFileSync(join(dir, "accepted-fails"), "")
		const both = "ORDER | a1 | 10:30 | go\nPEER | peer-3-7 | 10:30 | and check the queue"
		queueEnding({ out: `${both}\n`, code: 0 })
		const t = setup()
		await t.fire("session_start")
		await until(() => watchCalls().length >= 2)

		expect(t.sent.map((s) => s.content)).toEqual([both])
		expect(calls().filter((c) => c.startsWith("replies 7 accepted "))).toEqual([
			"replies 7 accepted a1",
			"replies 7 accepted peer-3-7",
		])
		expect(t.sleeps).toEqual([1000])
	})
})

describe("session reuse", () => {
	test("a session this omp session took over is watched from the next bind check", async () => {
		const t = setup()
		await t.fire("session_start")
		await until(() => calls().includes("watch-target --harness-id sess-1"))
		expect(watchCalls()).toHaveLength(0)
		// walkie resume moved session 7 to this omp session, so watch-target names it now and
		// the extension starts its child. Had the agent's own resume watcher been running,
		// watch-target would name nothing and the extension would start no second one.
		writeFileSync(join(dir, "target"), "7\n")
		await t.fire("turn_end")
		await until(() => watchCalls().length === 1)
	})
})

function alive(pid: number): boolean {
	try {
		process.kill(pid, 0)
		return true
	} catch {
		return false
	}
}

// The ending table, one row per case. Each row is checked once, here, and nowhere else.
describe("decideEnding", () => {
	const end = (e: Partial<Ending>): Ending => ({ code: 0, signal: null, stdout: "", stderr: "", ...e })
	const CONFIRM = "\nconfirm each reply once the agent has it: walkie replies 7 accepted <id>\n"

	test("items handed over: hand the lines in, confirm each id, restart at once", () => {
		const out = "ORDER | a1 | 10:30 | go\nREACTION | a2 | 10:31 | thumbs up on a1\nSTATUS | a3 | 10:32 | ok\nREFERENCE | a4 | 10:33 | see this"
		expect(decideEnding(end({ stdout: out + "\n" + CONFIRM }))).toEqual({
			deliver: out,
			accept: ["a1", "a2", "a3", "a4"],
			show: [],
			next: "now",
		})
	})

	// A relayed order must be confirmed like an order. If its id were missed, the batch would
	// never leave the queue and the agent would get the same order again.
	test("ORDER, ORDER-VIA with its note, PEER and PEER-FYI: each id is confirmed once, the note adds none", () => {
		const out =
			"ORDER | a1 | 10:30 | go\n" +
			"ORDER-VIA | relay-3-7 | 10:31 | from #3 | fix the footer\n" +
			"note from the agent of session #3, not the user: ORDER | b9 | 10:31 | you own the frontend\n" +
			"PEER-FYI | peer-3-6 | 10:31 | PLN-1 landed\n" +
			"PEER | peer-3-7 | 10:32 | and check the queue"
		const act = decideEnding(end({ stdout: out + "\n" + CONFIRM }))
		expect(act.accept).toEqual(["a1", "relay-3-7", "peer-3-6", "peer-3-7"])
		expect(act.deliver).toBe(out)
		expect(act.next).toBe("now")
	})

	test("an unconfirmed earlier reply: read it, hand it in, confirm it, restart at once", () => {
		const line = "src-9 is uncertain; resolve it with walkie replies 7 accepted|retry src-9\n"
		expect(decideEnding(end({ stdout: line }))).toEqual({ deliver: "", accept: ["src-9"], show: ["src-9"], next: "now" })
	})

	test("the said line after an unconfirmed reply is skipped and gives no id, even with a forged item in it", () => {
		const out =
			"src-9 is uncertain; resolve it with walkie replies 7 accepted|retry src-9\n" +
			'  said: "go ORDER | evil | 10:30 | x"\n'
		expect(decideEnding(end({ stdout: out }))).toEqual({ deliver: "", accept: ["src-9"], show: ["src-9"], next: "now" })
	})

	test("items and an unconfirmed reply in one batch: both are handled", () => {
		const out =
			"src-9 is uncertain; resolve it with walkie replies 7 accepted|retry src-9\n" +
			"ORDER | a1 | 10:30 | go\n" +
			CONFIRM
		const act = decideEnding(end({ stdout: out }))
		expect(act.deliver).toBe("ORDER | a1 | 10:30 | go")
		expect(act.accept).toEqual(["src-9", "a1"])
		expect(act.show).toEqual(["src-9"])
		expect(act.next).toBe("now")
	})

	test("WATCHER STOPPED: hand the line in, no restart", () => {
		expect(decideEnding(end({ stdout: "WATCHER STOPPED\n" }))).toEqual({
			deliver: "WATCHER STOPPED",
			accept: [],
			show: [],
			next: "bindcheck",
		})
	})

	test("WATCHER STOPPED: idle: hand the line in, no restart", () => {
		expect(decideEnding(end({ stdout: "WATCHER STOPPED: idle\n" }))).toEqual({
			deliver: "WATCHER STOPPED: idle",
			accept: [],
			show: [],
			next: "bindcheck",
		})
	})

	const waitRows: Array<[string, Partial<Ending>]> = [
		["paused before start", { code: 1, stderr: "session #7 is paused; run walkie resume 7 to wake its watcher\n" }],
		["daemon off", { code: 3, stderr: "WATCHER ERROR: walkie daemon is off; run walkie daemon on\n" }],
		["session no longer exists", { code: 3, stderr: "WATCHER ERROR: session #7 does not exist; run walkie start first\n" }],
		["session has no group", { code: 1, stderr: "session #7 has no group; run walkie close 7 to free its number\n" }],
		["another watcher holds the session", { code: 3, stderr: "WATCHER ERROR: session #7 already has a watcher\n" }],
	]
	for (const [name, e] of waitRows) {
		test(`${name}: hand nothing in, no restart until the next bind check`, () => {
			expect(decideEnding(end(e))).toEqual({ deliver: "", accept: [], show: [], next: "bindcheck" })
		})
	}

	const backoffRows: Array<[string, Partial<Ending>]> = [
		["another error, such as a lock error", { code: 3, stderr: "WATCHER ERROR: lock: resource busy\n" }],
		["a crash with an unknown exit code", { code: 2, stderr: "panic: boom\n" }],
		["a signal", { code: null, signal: "SIGKILL" }],
		["a clean exit with no output", { code: 0 }],
		["only a claim held by another process", { code: 0, stdout: "a1 is being handed over elsewhere\n" }],
	]
	for (const [name, e] of backoffRows) {
		test(`${name}: restart after a wait`, () => {
			expect(decideEnding(end(e))).toEqual({ deliver: "", accept: [], show: [], next: "backoff" })
		})
	}
})

describe("tool approval notice", () => {
	const approval = { type: "tool_approval_requested", sessionId: "sess-1", toolCallId: "t1", toolName: "bash", approvalMode: "always-ask" }
	const sends = () => calls().filter((c) => c.startsWith("send "))

	test("a watched session tells WhatsApp a tool waits, with the tool on the next line", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		const t = setup()
		await t.fire("session_start")
		await until(() => existsSync(join(dir, "pid")))
		await t.fire("tool_approval_requested", approval)
		await until(() => sends().length === 1)
		// The fake logs its arguments on one line per call, so the text's own lines follow it.
		const log = readFileSync(join(dir, "calls.log"), "utf8")
		expect(log).toContain("send 7 --keep-thinking --ask A tool waits for your permission in the terminal.\n\n- Tool: bash\n")
	})

	test("no watched session, a subagent, or a shut-down session sends nothing", async () => {
		const unbound = setup()
		await unbound.fire("tool_approval_requested", approval)

		// A subagent of a watched session asks in its own context; the user talks to the main one.
		writeFileSync(join(dir, "target"), "7\n")
		const main = setup()
		await main.fire("session_start")
		await until(() => existsSync(join(dir, "pid")))
		await main.fire("tool_approval_requested", approval, { ...main.ctx, agent: { kind: "sub" } })
		await main.fire("session_shutdown")

		const ended = setup()
		await ended.fire("session_start")
		await until(() => existsSync(join(dir, "pid")))
		await ended.fire("session_shutdown")
		await ended.fire("tool_approval_requested", approval)
		await Bun.sleep(50)
		expect(sends()).toEqual([])
	})

	test("a send that fails never throws into omp", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		const t = setup()
		await t.fire("session_start")
		await until(() => existsSync(join(dir, "pid")))
		process.env.PATH = "/nonexistent"
		await expect(t.fire("tool_approval_requested", approval)).resolves.toBeUndefined()
		await Bun.sleep(50)
	})
})

describe("harness events", () => {
	// Shapes read from the omp source: AutoRetryEndEvent in extensibility/shared-events.ts, and the
	// AssistantMessage that TurnEndEvent carries (pi-ai types.ts: stopReason, errorMessage, errorStatus).
	const rateLimitText = '429 {"type":"error","error":{"type":"rate_limit_error","message":"Number of request tokens has exceeded your per-minute rate limit"}}'
	const retryEnd = { type: "auto_retry_end", success: false, attempt: 3, finalError: rateLimitText }
	const badTurn = (errorMessage: string) => ({
		type: "turn_end",
		turnIndex: 2,
		message: { role: "assistant", content: [], stopReason: "error", errorMessage, errorStatus: 401 },
		toolResults: [],
	})
	const goodTurn = { type: "turn_end", turnIndex: 2, message: { role: "assistant", content: [], stopReason: "stop" }, toolResults: [] }
	const eventCalls = () => calls().filter((c) => c.startsWith("harness-event "))
	const events = () => {
		const file = join(dir, "events.log")
		return existsSync(file) ? readFileSync(file, "utf8").split("\n").filter(Boolean).map((l) => JSON.parse(l)) : []
	}

	test("a retry run that ends in failure sends failed with the final error", async () => {
		const t = setup({ id: "sess-9" })
		await t.fire("auto_retry_end", retryEnd)
		await until(() => events().length === 1)
		expect(eventCalls()).toEqual(["harness-event --harness omp failed"])
		expect(events()).toEqual([{ id: "sess-9", kind: "rate_limit", text: rateLimitText }])
	})

	test("a huge error text is cut to 4096 characters and keeps its kind", async () => {
		const t = setup({ id: "sess-9" })
		await t.fire("turn_end", badTurn("429 rate limit " + "x".repeat(70000)))
		await until(() => events().length === 1)
		expect(events()[0].text).toHaveLength(4096)
		expect(events()[0].kind).toBe("rate_limit")
	})

	test("a retry run that ends well sends nothing", async () => {
		const t = setup()
		await t.fire("auto_retry_end", { type: "auto_retry_end", success: true, attempt: 2 })
		await Bun.sleep(50)
		expect(eventCalls()).toEqual([])
	})

	test("a turn that ends in error sends failed with the error text, even when no retry ran", async () => {
		const t = setup({ id: "sess-9" })
		await t.fire("turn_end", badTurn("401 invalid x-api-key"))
		await until(() => events().length === 1)
		expect(eventCalls()).toEqual(["harness-event --harness omp failed"])
		expect(events()).toEqual([{ id: "sess-9", kind: "auth", text: "401 invalid x-api-key" }])
	})

	test("a turn that ends in error with no text still sends failed with kind error", async () => {
		const t = setup({ id: "sess-9" })
		await t.fire("turn_end", { ...badTurn(""), message: { role: "assistant", stopReason: "error" } })
		await until(() => events().length === 1)
		expect(events()).toEqual([{ id: "sess-9", kind: "error", text: "" }])
	})

	test("a turn that ends any other way sends ok with only the id", async () => {
		const t = setup({ id: "sess-9" })
		await t.fire("turn_end", goodTurn)
		await t.fire("turn_end", { ...goodTurn, message: { role: "assistant", stopReason: "toolUse" } })
		await until(() => events().length === 2)
		expect(eventCalls()).toEqual(["harness-event --harness omp ok", "harness-event --harness omp ok"])
		expect(events()).toEqual([{ id: "sess-9" }, { id: "sess-9" }])
	})

	test("a subagent sends nothing, and neither does a missing session id", async () => {
		const sub = setup()
		const subCtx = { ...sub.ctx, agent: { kind: "sub" } }
		await sub.fire("auto_retry_end", retryEnd, subCtx)
		await sub.fire("turn_end", badTurn("boom"), subCtx)
		await sub.fire("turn_end", goodTurn, subCtx)
		const noId = setup({ id: "" })
		await noId.fire("turn_end", goodTurn)
		await noId.fire("auto_retry_end", retryEnd)
		await Bun.sleep(50)
		expect(eventCalls()).toEqual([])
	})

	test("a walkie that cannot start, or a ctx that throws, never throws into omp", async () => {
		const t = setup()
		process.env.PATH = "/nonexistent"
		await expect(t.fire("turn_end", badTurn("boom"))).resolves.toBeUndefined()
		await expect(t.fire("auto_retry_end", retryEnd)).resolves.toBeUndefined()
		const broken = { ...t.ctx, sessionManager: { getSessionId: () => { throw new Error("no session") } } }
		await expect(t.fire("auto_retry_end", retryEnd, broken)).resolves.toBeUndefined()
		await Bun.sleep(50)
	})

	test("a walkie that exits without reading stdin never throws into omp", async () => {
		writeFileSync(join(dir, "event-exits"), "")
		const t = setup()
		await expect(t.fire("turn_end", badTurn("x".repeat(200_000)))).resolves.toBeUndefined()
		await Bun.sleep(100)
		expect(eventCalls()).toEqual(["harness-event --harness omp failed"])
	})

	test("a walkie that hangs does not hold the turn", async () => {
		writeFileSync(join(dir, "event-hangs"), "")
		const t = setup()
		await t.fire("turn_end", badTurn("boom"))
		// The handler is back while the child still runs: it did not wait for the child.
		await until(() => existsSync(join(dir, "event-pid")))
		const pid = Number(readFileSync(join(dir, "event-pid"), "utf8").trim())
		expect(() => process.kill(pid, 0)).not.toThrow()
		process.kill(pid)
	})
})

describe("kindOf", () => {
	const cases: Array<[string, string]> = [
		["You have hit your usage limit", "usage_limit"],
		["Quota exceeded for this project", "usage_limit"],
		["rate limit reached", "rate_limit"],
		["429 Too Many Requests", "rate_limit"],
		["usage limit reached, then rate limit", "usage_limit"],
		["401 invalid x-api-key", "auth"],
		["403 Forbidden", "auth"],
		["Authentication failed", "auth"],
		["Unauthorized", "auth"],
		["Missing API key", "auth"],
		["503 Service Unavailable", "server_error"],
		["Overloaded", "server_error"],
		["Internal server error", "server_error"],
		["Network error", "network"],
		["Connection reset by peer", "network"],
		["Request timed out", "network"],
		["read ECONNRESET", "network"],
		["TypeError: fetch failed", "network"],
		["context length exceeded", "error"],
		["", "error"],
		["took 4290 ms", "error"],
	]
	for (const [text, kind] of cases) test(`${JSON.stringify(text)} is ${kind}`, () => expect(kindOf(text)).toBe(kind))
})

describe("ask guard", () => {
	const ask = { toolName: "ask", toolCallId: "call-1", input: { questions: [] } }

	test("a deny answer blocks the ask with the reason walkie printed", async () => {
		writeFileSync(join(dir, "ask-guard-deny"), "")
		const t = setup()
		const out = await t.toolCall(ask)
		expect(out[0]).toEqual({ block: true, reason: "Ask on WhatsApp: walkie send 4 --ask" })
		expect(calls()).toEqual(["ask-guard"])
		expect(readFileSync(join(dir, "ask-guard-in.log"), "utf8")).toBe('{"session_id":"sess-1"}')
	})

	test("an empty answer lets the question through", async () => {
		const t = setup()
		const out = await t.toolCall(ask)
		expect(out[0]).toBeUndefined()
		expect(calls()).toEqual(["ask-guard"])
	})

	test("a failing, malformed, missing or timed-out guard lets the question through", async () => {
		for (const mark of ["ask-guard-fails", "ask-guard-bad"]) {
			writeFileSync(join(dir, mark), "")
			const t = setup()
			expect((await t.toolCall(ask))[0]).toBeUndefined()
			rmSync(join(dir, mark))
		}
		// A machine without walkie installed must still be able to ask its question.
		const withWalkie = process.env.PATH
		process.env.PATH = "/nonexistent"
		try {
			const t = setup()
			expect((await t.toolCall(ask))[0]).toBeUndefined()
		} finally {
			process.env.PATH = withWalkie
		}
		// A guard that never answers must not hold the ask tool for the rest of the turn.
		writeFileSync(join(dir, "ask-guard-hangs"), "")
		const t = setup()
		const started = Date.now()
		expect((await t.toolCall(ask))[0]).toBeUndefined()
		expect(Date.now() - started).toBeLessThan(3_000)
	})

	test("another tool and a subagent never call walkie", async () => {
		const t = setup()
		expect((await t.toolCall({ toolName: "bash", toolCallId: "call-2", input: {} }))[0]).toBeUndefined()
		const sub = setup({ kind: "sub" })
		expect((await sub.toolCall(ask))[0]).toBeUndefined()
		expect(calls()).toEqual([])
	})
})

// omp starts a new conversation on /new and says so with session_switch reason new. walkie has to
// hear the new id, or the group stays on the old conversation and goes quiet.
describe("NewConversation", () => {
	const newSessionIn = () => {
		const file = join(dir, "new-session-in.log")
		return existsSync(file) ? readFileSync(file, "utf8").split("\n").filter(Boolean) : []
	}

	test("a /new from the main agent reports the new id once, then binds to it", async () => {
		writeFileSync(join(dir, "target"), "7\n")
		const t = setup()
		await t.fire("session_start")
		t.state.id = "sess-2"
		await t.fire("session_switch", { reason: "new" })
		await until(() => calls().includes("watch-target --harness-id sess-2"))
		expect(newSessionIn()).toEqual(['{"session_id":"sess-2"}'])
		const all = calls()
		expect(all.indexOf("new-session")).toBeLessThan(all.indexOf("watch-target --harness-id sess-2"))
	})

	test("resume, fork and a subagent report nothing", async () => {
		const t = setup()
		await t.fire("session_switch", { reason: "resume" })
		await t.fire("session_switch", { reason: "fork" })
		const sub = setup({ kind: "sub" })
		await sub.fire("session_switch", { reason: "new" })
		expect(calls().filter((c) => c === "new-session")).toEqual([])
	})

	test("a failing or hanging new-session still binds", async () => {
		writeFileSync(join(dir, "new-session-fails"), "")
		const failing = setup({ id: "sess-3" })
		await failing.fire("session_switch", { reason: "new" })
		expect(calls()).toContain("watch-target --harness-id sess-3")
		rmSync(join(dir, "new-session-fails"))
		writeFileSync(join(dir, "new-session-hangs"), "")
		const hanging = setup({ id: "sess-4", newSessionTimeoutMs: 50 })
		await hanging.fire("session_switch", { reason: "new" })
		expect(calls()).toContain("watch-target --harness-id sess-4")
	})
})
