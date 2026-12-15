// Tests for the pi walkie extension.
//
// A fake `walkie` script sits first on PATH, and PATH holds nothing else that could hold the
// real binary. So no test can reach the installed walkie, its daemon or its state folder.
// The fake logs every call and keeps what it was given on stdin.
import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import extension, { kindOf } from "./walkie"

const FAKE_WALKIE = `#!/bin/sh
D="$WALKIE_FAKE_DIR"
echo "$*" >> "$D/calls.log"
if [ "$1" = watch-target ]; then [ -f "$D/target" ] && cat "$D/target"; exit 0; fi
if [ -f "$D/event-hangs" ]; then echo $$ > "$D/event-pid"; exec sleep 30; fi
# Exit without reading stdin, as a walkie that dies early would.
[ -f "$D/event-exits" ] && exit 2
printf '%s\\n' "$(cat)" >> "$D/events.log"
exit 0
`

let dir: string
let oldPath: string | undefined

beforeEach(() => {
	dir = mkdtempSync(join(tmpdir(), "walkie-pi-test-"))
	mkdirSync(join(dir, "bin"))
	writeFileSync(join(dir, "bin", "walkie"), FAKE_WALKIE)
	chmodSync(join(dir, "bin", "walkie"), 0o755)
	oldPath = process.env.PATH
	process.env.PATH = `${join(dir, "bin")}:/usr/bin:/bin`
	process.env.WALKIE_FAKE_DIR = dir
})

afterEach(async () => {
	await Bun.sleep(20)
	process.env.PATH = oldPath
	delete process.env.WALKIE_FAKE_DIR
	rmSync(dir, { recursive: true, force: true })
})

function calls(): string[] {
	const file = join(dir, "calls.log")
	return existsSync(file) ? readFileSync(file, "utf8").split("\n").filter(Boolean) : []
}

function events(): any[] {
	const file = join(dir, "events.log")
	return existsSync(file) ? readFileSync(file, "utf8").split("\n").filter(Boolean).map((l) => JSON.parse(l)) : []
}

async function until(cond: () => boolean, ms = 4000) {
	const end = Date.now() + ms
	while (!cond()) {
		if (Date.now() > end) throw new Error(`timed out; calls so far: ${JSON.stringify(calls())}`)
		await Bun.sleep(5)
	}
}

// A fake pi and ctx: just enough of the pi extension API for the extension to run.
function setup(id = "sess-1") {
	const handlers: Record<string, Array<(event: any, ctx: any) => unknown>> = {}
	const sent: string[] = []
	const pi = {
		on: (name: string, fn: (event: any, ctx: any) => unknown) => {
			;(handlers[name] ??= []).push(fn)
		},
		sendUserMessage: (content: string) => void sent.push(content),
	}
	const ctx = { sessionManager: { getSessionId: () => id } }
	extension(pi as any)
	return {
		handlers,
		sent,
		ctx,
		fire: async (name: string, event: unknown, withCtx: any = ctx) => {
			for (const fn of handlers[name] ?? []) await fn(event, withCtx)
		},
	}
}

// Shapes read from pi 1.4.0 (@earendil-works/pi-coding-agent): TurnEndEvent in
// dist/core/extensions/types.d.ts, and the AssistantMessage in pi-ai (stopReason, errorMessage).
// pi sets `outcome` from message.stopReason right before it fires turn_end.
const rateLimitText = '429 {"type":"error","error":{"type":"rate_limit_error","message":"Number of request tokens has exceeded your per-minute rate limit"}}'
const turn = (outcome: string, message: object) => ({
	type: "turn_end",
	turnIndex: 2,
	outcome,
	message: { role: "assistant", content: [], ...message },
	toolResults: [],
	entries: [],
	continue: false,
})
const badTurn = (errorMessage?: string) => turn("error", { stopReason: "error", errorMessage })
const goodTurn = turn("completed", { stopReason: "stop" })
const abortedTurn = turn("aborted", { stopReason: "aborted" })

describe("turn_end", () => {
	test("a turn that ends in error sends failed with the error text and its kind", async () => {
		const t = setup("sess-9")
		await t.fire("turn_end", badTurn(rateLimitText))
		await until(() => events().length === 1)
		expect(calls()).toEqual(["harness-event --harness pi failed"])
		expect(events()).toEqual([{ id: "sess-9", kind: "rate_limit", text: rateLimitText }])
	})

	test("a huge error text is cut to 4096 characters and keeps its kind", async () => {
		const t = setup("sess-9")
		await t.fire("turn_end", badTurn("429 rate limit " + "x".repeat(70000)))
		await until(() => events().length === 1)
		expect(events()[0].text).toHaveLength(4096)
		expect(events()[0].kind).toBe("rate_limit")
	})

	test("a turn that ends in error with no text still sends failed with kind error", async () => {
		const t = setup("sess-9")
		await t.fire("turn_end", badTurn())
		await until(() => events().length === 1)
		expect(events()).toEqual([{ id: "sess-9", kind: "error", text: "" }])
	})

	test("a turn that completes sends ok with only the id", async () => {
		const t = setup("sess-9")
		await t.fire("turn_end", goodTurn)
		await until(() => events().length === 1)
		expect(calls()).toEqual(["harness-event --harness pi ok"])
		expect(events()).toEqual([{ id: "sess-9" }])
	})

	test("a turn the user aborted sends nothing", async () => {
		const t = setup()
		await t.fire("turn_end", abortedTurn)
		await Bun.sleep(50)
		expect(calls()).toEqual([])
	})

	test("a missing session id sends nothing", async () => {
		const t = setup("")
		await t.fire("turn_end", badTurn("boom"))
		await t.fire("turn_end", goodTurn)
		await Bun.sleep(50)
		expect(calls()).toEqual([])
	})

	// session_start only acts for a recovery, which the recovery tests below cover.
	test("the extension listens to session_start and turn_end and nothing else", () => {
		expect(Object.keys(setup().handlers)).toEqual(["session_start", "turn_end"])
	})

	test("a walkie that cannot start, or a ctx that throws, never throws into pi", async () => {
		const t = setup()
		process.env.PATH = "/nonexistent"
		await expect(t.fire("turn_end", badTurn("boom"))).resolves.toBeUndefined()
		await expect(t.fire("turn_end", goodTurn)).resolves.toBeUndefined()
		const broken = { sessionManager: { getSessionId: () => { throw new Error("no session") } } }
		await expect(t.fire("turn_end", badTurn("boom"), broken)).resolves.toBeUndefined()
		await Bun.sleep(50)
	})

	test("a walkie that exits without reading stdin never throws into pi", async () => {
		writeFileSync(join(dir, "event-exits"), "")
		const t = setup()
		await expect(t.fire("turn_end", badTurn("x".repeat(200_000)))).resolves.toBeUndefined()
		await Bun.sleep(100)
		expect(calls()).toEqual(["harness-event --harness pi failed"])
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

// A recovery reopens a pi conversation with a claim in its environment. pi has no watcher of its
// own, so the extension tells the agent to resume its walkie session through its background jobs.
describe("recovery", () => {
	const start = { type: "session_start", reason: "startup" }
	afterEach(() => {
		delete process.env.WALKIE_RECOVER
	})

	test("a recovered conversation is told to resume its walkie session", async () => {
		process.env.WALKIE_RECOVER = "7:a1b2c3d4e5f6a7b8a1b2c3d4e5f6a7b8"
		writeFileSync(join(dir, "target"), "resume 7\n")
		const t = setup("sess-9")
		await t.fire("session_start", start)
		expect(calls()).toEqual(["watch-target --harness-id sess-9"])
		expect(t.sent).toHaveLength(1)
		expect(t.sent[0]).toContain("walkie resume 7")
	})

	test("without a recovery claim session_start asks walkie nothing", async () => {
		writeFileSync(join(dir, "target"), "resume 7\n")
		const t = setup("sess-9")
		await t.fire("session_start", start)
		expect(calls()).toEqual([])
		expect(t.sent).toEqual([])
	})

	test("an answer that is not a resume hands nothing in", async () => {
		process.env.WALKIE_RECOVER = "7:a1b2c3d4e5f6a7b8a1b2c3d4e5f6a7b8"
		writeFileSync(join(dir, "target"), "7\n")
		const t = setup("sess-9")
		await t.fire("session_start", start)
		expect(t.sent).toEqual([])
	})
})

describe("kindOf", () => {
	test("reads the kind from the error text, and falls back to error", () => {
		expect(kindOf("You have hit your usage limit")).toBe("usage_limit")
		expect(kindOf("429 Too Many Requests: rate limit")).toBe("rate_limit")
		expect(kindOf("401 invalid x-api-key")).toBe("auth")
		expect(kindOf("529 overloaded")).toBe("server_error")
		expect(kindOf("fetch failed")).toBe("network")
		expect(kindOf("something odd")).toBe("error")
	})
})
