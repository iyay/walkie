package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/wiring"
)

// Skill checks cover the linked bundle; the separate budget check reads only the core.
func readDoc(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../../..", name))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if name == "SKILL.md" {
		seen := map[string]bool{}
		for _, match := range wiring.SkillLink.FindAllStringSubmatch(text, -1) {
			rel := filepath.ToSlash(filepath.Clean(match[1]))
			if strings.HasPrefix(rel, "references/") && filepath.Ext(rel) == ".md" && !seen[rel] {
				seen[rel] = true
				data = append(data, []byte("\n"+readDoc(t, rel))...)
			}
		}
	}
	return string(data)
}

// scriptName finds a walkie shell script by name. The scripts are gone, so only the hook stubs
// that harness settings still run may be named: the ask guard, the watch guard, the resume hint,
// the channel hint, the permission guard and the harness event hook.
var scriptName = regexp.MustCompile(`walkie-[a-z-]+\.sh`)

// userDocNames lists the docs a user reads: the README and every page under docs/. The README
// is a short front page and its long parts live in docs/, so wording that must stay gone is
// checked in all of them.
func userDocNames(t *testing.T) []string {
	t.Helper()
	pages, err := filepath.Glob("../../../docs/*.md")
	if err != nil || len(pages) == 0 {
		t.Fatalf("no docs found: %v", err)
	}
	names := []string{"README.md"}
	for _, page := range pages {
		names = append(names, "docs/"+filepath.Base(page))
	}
	return names
}

// readUserDocs joins every user doc, for a check that some wording is in none of them.
func readUserDocs(t *testing.T) string {
	t.Helper()
	var docs []string
	for _, name := range userDocNames(t) {
		docs = append(docs, readDoc(t, name))
	}
	return strings.Join(docs, "\n")
}

// readForGone is what a check for gone wording reads for one doc: the file itself, or every
// user doc when the doc is the README or a page under docs/.
func readForGone(t *testing.T, name string) string {
	t.Helper()
	if name == "README.md" || strings.HasPrefix(name, "docs/") {
		return readUserDocs(t)
	}
	return readDoc(t, name)
}

func scriptsNamed(text string) []string {
	var found []string
	for _, m := range scriptName.FindAllString(text, -1) {
		if m != "walkie-ask-guard.sh" && m != "walkie-watch-guard.sh" && m != "walkie-resume-hint.sh" && m != "walkie-channel-hint.sh" && m != "walkie-permission-guard.sh" && m != "walkie-harness-event.sh" && m != "walkie-skill-seen.sh" && m != "walkie-beta-install.sh" {
			found = append(found, m)
		}
	}
	return found
}

// TestSkillDoc keeps SKILL.md on the binary: an agent reads it as orders, so a path that no
// longer exists sends the agent nowhere.
func TestSkillDoc(t *testing.T) {
	skill := readDoc(t, "SKILL.md")
	if strings.Contains(skill, "scripts/") {
		t.Error("SKILL.md names the scripts/ folder")
	}
	if found := scriptsNamed(skill); len(found) > 0 {
		t.Errorf("SKILL.md names removed scripts: %v", found)
	}
	for _, want := range []string{
		// Each harness wakes up its own way, so each has its own watch call.
		"`walkie up` with the Bash tool and `run_in_background: true`",
		`{"command": "walkie up", "async": true, "timeout": 0}`,
		"`walkie up --no-watch",
		"walkie up --model",
		"walkie watch <n> --detach",
		"walkie resume <n> --detach",
		// A bare resume finds this shell's own session, and Codex comes back detached by itself.
		"run `walkie resume` with no number",
		"walkie exit <n>",
		// A refused group create keeps the account restricted for longer.
		"Never retry the create",
		// The agent confirms each reply, or the batch stays waiting.
		"walkie replies <n> accepted <id>",
		// /new in a group starts a new conversation and is never an order.
		"A message that is only `/new` in a session group",
		"walkie daemon off",
		"walkie sleep on",
		"walkie login on",
		"walkie transcribe",
		"~/.local/bin/walkie",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
	// What the binary really prints and does, so an agent never acts on a promise it breaks.
	for _, want := range []string{
		// A reaction line carries the reaction's own id, not the message it is on.
		// A reaction and a swipe-reply name the message they are on.
		"`<emoji> on <message id>`",
		"`(reply to <message id>)`",
		// A watcher that stops by itself tells the group, so the agent sends nothing for it.
		"already told the group once with a loud push",
		"refused a reply four times",
		"· harness <name> ·",
		// Codex tells a WhatsApp prompt from a terminal one by this first line.
		"WhatsApp, walkie session #<n>:",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
	// The installer writes the hook wiring once the user says yes, so no doc may say it never does.
	for _, name := range []string{"SKILL.md", "README.md"} {
		doc := readForGone(t, name)
		for _, gone := range []string{"never wires", "never edits the harness settings"} {
			if strings.Contains(doc, gone) {
				t.Errorf("%s still says %q", name, gone)
			}
		}
	}
	// Codex gets its replies from the detached loop; a --once run would compete with it for
	// the same items, and the old poll header is gone with the scripts.
	for _, gone := range []string{"--once", "NEW WHATSAPP MESSAGES:", "bare emoji", "polls every 3 s", "the message with that message id", "else `WALKIE_NTFY_URL`", "lists every command", "never push on their own", "pushes to the phone only with `--notify`"} {
		if strings.Contains(skill, gone) {
			t.Errorf("SKILL.md still says %q", gone)
		}
	}
}

// TestSkillDocProjectNames keeps the instructions on the names this release makes, so an agent
// never promises the old bracket name or a setting a session cannot read.
func TestSkillDocProjectNames(t *testing.T) {
	skill, readme := readDoc(t, "SKILL.md"), readDoc(t, "docs/daemon.md")
	for _, want := range []string{
		"`Session <n>`",
		"`[<tag>] <project>`",
		"a word given to start is still accepted and names nothing",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
	for _, gone := range []string{"[<n> <TAG>] <Label>", "`Project: <repo>`", "the label is public: it is the push title", "<code> • <project>", "#4 cc"} {
		if strings.Contains(skill, gone) {
			t.Errorf("SKILL.md still says %q", gone)
		}
	}
	for _, gone := range []string{"<code> • <project>", "#4 cc", "group codes"} {
		if strings.Contains(readUserDocs(t), gone) {
			t.Errorf("the README or docs/ still say %q", gone)
		}
	}
	for _, want := range []string{"`Session <n>`", "`[<tag>] <project>`"} {
		if !strings.Contains(readme, want) {
			t.Errorf("docs/daemon.md is missing %q", want)
		}
	}
}

// between is the text after open up to the first close, for reading one call's arguments.
func between(text, open, close string) (string, bool) {
	_, after, ok := strings.Cut(text, open)
	if !ok {
		return "", false
	}
	args, _, ok := strings.Cut(after, close)
	return args, ok
}

// quotedStart says whether the text still shows an argument after a start command, in any
// quote. A start takes no label now, so an argument in the docs teaches the wrong call.
func quotedStart(text string) bool {
	for _, quote := range []string{`walkie start "`, "walkie start '", "walkie start `"} {
		if strings.Contains(text, quote) {
			return true
		}
	}
	return false
}

// TestIntegrationDocNamesTheProjectRule keeps the OpenCode integration and the stub it installs
// on the same naming rule as SKILL.md, so a harness never learns the old label advice.
func TestIntegrationDocNamesTheProjectRule(t *testing.T) {
	plugin := readDoc(t, "integrations/opencode/walkie.ts")
	readme := readDoc(t, "integrations/opencode/README.md")

	// The start call carries no label: the group takes the project folder of the folder it runs in.
	// Only the start arguments are read, since the launch command legitimately reads prompt.text.
	args, ok := between(plugin, `runWalkie(["start"`, ")")
	if !ok {
		t.Fatal("the plugin no longer calls runWalkie with a start")
	}
	for _, banned := range []string{"label", "prompt", ".text"} {
		if strings.Contains(args, banned) {
			t.Errorf("the plugin still feeds %q into walkie start: %s", banned, args)
		}
	}
	if !strings.Contains(args, "--harness-id") {
		t.Error("the plugin must still bind the harness session id")
	}

	// Neither file may bring back the old advice, the old group tag or a start argument.
	for name, text := range map[string]string{"walkie.ts": plugin, "README.md": readme} {
		if strings.Contains(text, "never a client or project name") || strings.Contains(text, "`OC` tag") {
			t.Errorf("%s still teaches the old label rule", name)
		}
		if quotedStart(text) {
			t.Errorf("%s still shows an argument after walkie start", name)
		}
	}
	if !strings.Contains(readme, "walkie start --harness OpenCode --harness-id <sessionID>") {
		t.Error("README must show walkie start without a label")
	}
	if quotedStart(wiring.WalkieSkillStub) || !strings.Contains(wiring.WalkieSkillStub, "walkie start") {
		t.Error("the installed stub must document walkie start with no label")
	}
}

// TestNoEmojiApprovesARiskyAction keeps every section that speaks of emoji approval on one
// rule. The binary does not say which message a reply or a reaction is on, so an emoji meant
// for an older question could otherwise approve a push it was never on.
func TestNoEmojiApprovesARiskyAction(t *testing.T) {
	skill, readme := readDoc(t, "SKILL.md"), readDoc(t, "docs/usage.md")
	// The REACTION kind, the Emoji section and the Rules section each state both rules: an
	// emoji is a yes to a push or deploy only when its line names that question, and never
	// to a destructive command or a production write.
	for _, rule := range []string{
		"An emoji approves a push or a deploy only when its line names that question's id",
		"No emoji approves a command on the destructive list or a production write",
	} {
		if got := strings.Count(skill, rule); got < 3 {
			t.Errorf("SKILL.md states %q %d times, want it in REACTION, Emoji and Rules", rule, got)
		}
	}
	// A voice note's transcript or a photo caption can mishear or mislead, so a push or deploy
	// still needs a typed yes unless an emoji's line names the question.
	if !strings.Contains(skill, "Pushes and deploys need the user's typed yes too") {
		t.Error("SKILL.md Rules no longer ask for a typed yes on a push or deploy")
	}
	if !strings.Contains(readme, "No emoji approves a destructive command") {
		t.Error("docs/usage.md does not say that no emoji approves a destructive command")
	}
	for _, gone := range []string{
		"does not say which message",
		"against your newest question",
		"deploys and pushes the user asked about included",
		"clear agreeing emoji sent as a plain reply to a question that named them",
		"Pushes and deploys need a reply",
	} {
		for name, text := range map[string]string{"SKILL.md": skill, "README.md or docs/": readUserDocs(t)} {
			if strings.Contains(text, gone) {
				t.Errorf("%s still lets an emoji approve a risky action: %q", name, gone)
			}
		}
	}
}

// TestReadmeCommandsAreInSkill keeps the docs in step: a command the README or docs/ teach the
// user must also be one the agent knows.
func TestReadmeCommandsAreInSkill(t *testing.T) {
	readme, skill := readUserDocs(t), readDoc(t, "SKILL.md")
	if found := scriptsNamed(readme); len(found) > 0 {
		t.Errorf("the README or docs/ name removed scripts: %v", found)
	}
	commands := regexp.MustCompile("`walkie ([a-z-]+)").FindAllStringSubmatch(readme, -1)
	if len(commands) == 0 {
		t.Fatal("the README and docs/ name no walkie command")
	}
	for _, m := range commands {
		if !strings.Contains(skill, "walkie "+m[1]) {
			t.Errorf("the README or docs/ name `walkie %s`, which SKILL.md never mentions", m[1])
		}
	}
	for name, want := range map[string]string{"docs/usage.md": "/walkie close", "docs/install.md": "Authorization", "docs/hooks.md": "while the terminal is the channel"} {
		if !strings.Contains(readDoc(t, name), want) {
			t.Errorf("%s is missing %q", name, want)
		}
	}
}

// TestGoCommentsNameNoRemovedScript keeps the code from pointing a reader at a deleted file.
// The installer may name the hook it writes.
func TestGoCommentsNameNoRemovedScript(t *testing.T) {
	for _, f := range goFiles(t) {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, err := os.ReadFile(meowFile(f))
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if found := scriptsNamed(text); len(found) > 0 {
			t.Errorf("%s names removed scripts: %v", f, found)
		}
		if strings.Contains(text, "scripts/") {
			t.Errorf("%s names the scripts/ folder", f)
		}
		// The pin is sent once and never edited, so no status call shows on it.
		for _, stale := range []string{"changes the pin", "pin shows", "on a session's pin", "part of a session's pin"} {
			if strings.Contains(text, stale) {
				t.Errorf("%s says a status call changes the pin (%q)", f, stale)
			}
		}
	}
}

func TestResumeBlockersCloseKeepsTheHarness(t *testing.T) {
	// close ends the session and leaves the harness running; only exit ends the harness.
	skill := readDoc(t, "SKILL.md")
	for _, line := range strings.Split(skill, "\n") {
		if strings.HasPrefix(line, "- `/walkie close`") {
			if strings.Contains(line, "walkie exit") || !strings.Contains(line, "the harness keeps running") {
				t.Fatalf("the close entry still ends the harness: %q", line)
			}
			return
		}
	}
	t.Fatal("SKILL.md has no /walkie close entry")
}

func TestSkillDocLaunchOverrideGetsItsFlag(t *testing.T) {
	// A launch.json entry keeps its command but walkie always adds the harness's no-permission
	// flag, so no doc may promise an override runs untouched.
	for _, name := range []string{"SKILL.md", "docs/usage.md"} {
		doc := readDoc(t, name)
		for _, stale := range []string{"runs exactly as given", "runs as given", "no flag added"} {
			if strings.Contains(readForGone(t, name), stale) {
				t.Errorf("%s still says %q", name, stale)
			}
		}
		for _, want := range []string{"keeps its command", "no-permission flag", "never writes `launch.json`"} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
}

func TestSkillDocExitOrderEndsTheHarness(t *testing.T) {
	// A WhatsApp order to exit or keluar ends the agent too, so it maps to walkie exit, not close.
	skill := readDoc(t, "SKILL.md")
	for _, line := range strings.Split(skill, "\n") {
		if strings.HasPrefix(line, "- `/walkie exit") {
			for _, want := range []string{"WhatsApp order to exit", "keluar", "counts as `/walkie exit`"} {
				if !strings.Contains(line, want) {
					t.Fatalf("the exit entry lacks %q: %q", want, line)
				}
			}
			return
		}
	}
	t.Fatal("SKILL.md has no /walkie exit entry")
}

func TestSkillDocExitReportsPendingCodexExit(t *testing.T) {
	skill, readme := readDoc(t, "SKILL.md"), readDoc(t, "docs/usage.md")
	for _, want := range []string{"pending", "walkie exit --status", "walkie exit pending:", "before cleanup"} {
		if !strings.Contains(skill, want) {
			t.Fatalf("exit instructions lack %q", want)
		}
	}
	if !strings.Contains(readme, "--no-daemon") || !strings.Contains(readme, "pending") {
		t.Fatal("docs/usage.md does not explain conditional Codex CLI exit")
	}
}

func TestSkillDocExitUsesOpenCodeTool(t *testing.T) {
	// OpenCode's plugin owns its exit, so the agent must call walkie_exit and leave the client
	// running instead of signalling it.
	skill := readDoc(t, "SKILL.md")
	entry := ""
	for _, line := range strings.Split(skill, "\n") {
		if strings.HasPrefix(line, "- `/walkie exit") {
			entry = line
			break
		}
	}
	if entry == "" {
		t.Fatal("SKILL.md has no /walkie exit entry")
	}
	for _, want := range []string{"walkie_exit", "OpenCode keeps running", "Ctrl+C", "not a close", "leave both the WhatsApp session and OpenCode running"} {
		if !strings.Contains(entry, want) {
			t.Fatalf("the exit entry lacks %q: %q", want, entry)
		}
	}
}

// TestIntegrationDocOpenCodeExitTool keeps the OpenCode integration page on the one tool the
// agent uses there and on the manual exit it must promise.
func TestIntegrationDocOpenCodeExitTool(t *testing.T) {
	readme := readDoc(t, "integrations/opencode/README.md")
	for _, want := range []string{"walkie_exit", "execution context", "Ctrl+C", "never ends OpenCode", "leave both the WhatsApp session and OpenCode running"} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md is missing %q", want)
		}
	}
	for name, text := range map[string]string{
		"SKILL.md":                        readDoc(t, "SKILL.md"),
		"README.md or docs/":              readUserDocs(t),
		"integrations/opencode/README.md": readme,
	} {
		if strings.Contains(text, "ends OpenCode automatically") || strings.Contains(text, "exits OpenCode automatically") {
			t.Errorf("%s promises an automatic exit that does not happen", name)
		}
	}
}

// TestWatcherDoc keeps both docs on the watcher that stays alive. An agent reads SKILL.md as
// orders, so a stop list that no longer holds makes it restart a watcher that is still running.
func TestWatcherDoc(t *testing.T) {
	skill, hooks, daemon := readDoc(t, "SKILL.md"), readDoc(t, "docs/hooks.md"), readDoc(t, "docs/daemon.md")
	for _, want := range []string{
		// A walkie-side failure retries and pushes once after 2 minutes.
		"retries on its own",
		"one emergency push after 2 minutes",
		// The idle stop counts from the last item, so a retry never resets it.
		"idle clock",
		"the last item",
		// A detached watcher parks the problem replies and keeps going.
		"parks",
		"`walkie replies <n> retry <id>`",
		// The two Claude Code hooks and the omp extension.
		"`walkie watch-guard`",
		"`walkie resume-hint`",
		"`walkie channel-hint`",
		"integrations/claude/walkie-watch-guard.sh",
		"integrations/claude/walkie-resume-hint.sh",
		"integrations/claude/walkie-channel-hint.sh",
		// `walkie update` wires the channel hint only into a settings file that already runs a walkie hook.
		// Any other settings file needs `walkie install` again.
		"run `walkie install` again",
		"`walkie watch-target --harness-id <id>`",
		"~/.omp/agent/extensions/walkie.ts",
		"fallback",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
	for _, want := range []string{"`walkie watch-guard`", "`walkie resume-hint`", "`walkie channel-hint`", "run `walkie install` again", "~/.omp/agent/extensions/walkie.ts", `"Stop"`, `"SessionStart"`, `"UserPromptSubmit"`} {
		if !strings.Contains(hooks, want) {
			t.Errorf("docs/hooks.md is missing %q", want)
		}
	}
	// The old stop list must not come back, reworded or beside the new text.
	for _, gone := range []string{
		"never prints to the session. It stops",
		"nothing moves until the watcher is back",
		"Fix the cause, then start `walkie watch <n> --detach` again",
		"then run `walkie watch <n> --detach` again",
		"watcher stops with a notice naming the item",
		"keeps running until `walkie stop <n>` or one of the stops below",
		"unavailable or unlinked, and a dropped WhatsApp link all end this way",
		"Then start the watcher again with the call for your harness above",
		"something failed. The notice carries",
	} {
		if strings.Contains(skill, gone) {
			t.Errorf("SKILL.md still says %q", gone)
		}
	}
	for _, gone := range []string{
		"In Codex the background watcher sends its own notice and push when it stops",
		"then restart the watcher",
	} {
		if strings.Contains(readUserDocs(t), gone) {
			t.Errorf("the README or docs/ still say %q", gone)
		}
	}
	// The omp extension does not start the child again after any WATCHER STOPPED, so the doc must
	// not tell an omp agent to start nothing. It must also check the extension really runs.
	for _, gone := range []string{
		"so start and restart nothing",
		"In omp with the extension, it confirms each item and restarts the watcher itself: do neither.",
		"(the file `~/.omp/agent/extensions/walkie.ts` exists)",
		"It blocks one stop at most",
	} {
		if strings.Contains(skill, gone) {
			t.Errorf("SKILL.md still says %q", gone)
		}
	}
	for _, want := range []string{
		// A stub file proves nothing; the list line does.
		"`watching yes`",
		"no-op stub",
		// The extension restarts after items and crashes only.
		"after items and crashes",
		"never after `WATCHER STOPPED`",
		// After an idle stop the agent resumes; after a pause nobody does until the user resumes.
		"After `WATCHER STOPPED: idle` while work still runs, run `walkie resume`",
		"until the user resumes",
		// The agent's own resume watcher is the agent's to confirm.
		"watcher that `walkie resume` started is yours",
		"once per turn end",
		"· 1 reply refused",
		"holds for OpenCode too",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
	for _, line := range strings.Split(skill, "\n") {
		if strings.Contains(line, "omp with the extension") && strings.Contains(line, "start and restart nothing") {
			t.Errorf("SKILL.md tells an omp agent with the extension to start nothing: %q", line)
		}
	}
	for _, want := range []string{"only after that push", "keeps waiting"} {
		if !strings.Contains(daemon, want) {
			t.Errorf("docs/daemon.md is missing %q", want)
		}
	}
	if strings.Contains(readUserDocs(t), "and sends one push after 2 minutes. When the daemon answers again") {
		t.Error("the README or docs/ tie the back-online message to the retry alone")
	}
	// Only the idle stop and a real error end a Codex watcher, so no line may tell the agent to
	// start a detached watcher again for any other reason.
	for _, line := range strings.Split(skill, "\n") {
		if strings.Contains(line, "`walkie watch <n> --detach`") && strings.Contains(line, "again") &&
			!strings.Contains(line, "idle") && !strings.Contains(line, "6 hours") && !strings.Contains(line, "WATCHER ERROR") {
			t.Errorf("SKILL.md tells a Codex agent to start the detached watcher again: %q", line)
		}
	}
}

// TestHarnessFailureDoc keeps both docs on the two messages walkie sends when a harness stops or
// a turn fails. The agent reads SKILL.md as orders, so it must know these come from the daemon and
// that `walkie update` wires new hooks only into a settings file that already runs a walkie hook.
// Any other settings file needs `walkie install` again.
func TestHarnessFailureDoc(t *testing.T) {
	skill, readme := readDoc(t, "SKILL.md"), readDoc(t, "docs/hooks.md")
	for _, want := range []string{
		"`*walkie:* <Harness> stopped.`",
		"`*walkie:* <Harness> turn failed: <kind>.`",
		"Reply here to try again.",
		"never send these two messages yourself",
		"`walkie harness-event`",
		"integrations/claude/walkie-harness-event.sh",
		"integrations/codex/walkie-harness-event.sh",
		"integrations/pi/walkie.ts",
		"`StopFailure`",
		"`PostModelRequest`",
		// A settings file that runs no walkie hook only gets these hooks by installing again.
		"gets these hooks only once the user has run `walkie install` again",
		// Each harness names its own settings file.
		"wires the Claude Code hooks into `~/.claude/settings.json` and the Codex hooks into `~/.codex/hooks.json`",
		// Only Claude Code tells a failed turn at once; the others hold it for a good turn to cancel it.
		"A turn failure from Codex, omp, pi or OpenCode waits 2 minutes and is dropped when a good turn follows, while a Claude Code turn failure is told at once.",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
	for _, want := range []string{
		"`StopFailure`",
		"`PostModelRequest`",
		"~/.claude/hooks/walkie-harness-event.sh",
		"~/.codex/hooks/walkie-harness-event.sh",
		"~/.pi/agent/extensions/walkie.ts",
		"`/hooks`",
		"gets these hooks only when you run `walkie install` again",
		"A turn failure from Codex, omp, pi or OpenCode waits 2 minutes and is dropped when a good turn follows, while a Claude Code turn failure is told at once.",
		"restart pi after the install.",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("docs/hooks.md is missing %q", want)
		}
	}
}

// TestSkillCodexSessionReuse keeps the docs on how a Codex start offers a stopped thread's
// session and how the agent finishes that choice. The agent follows SKILL.md as orders, so a
// missing step would start a second watcher or make a group the user did not ask for.
func TestSkillCodexSessionReuse(t *testing.T) {
	skill, readme := readDoc(t, "SKILL.md"), readDoc(t, "docs/usage.md")
	for name, doc := range map[string]string{"SKILL.md": skill, "docs/usage.md": readme} {
		for _, want := range []string{
			"REUSE AVAILABLE",
			"exits 3",
			"walkie resume <n> --offer <offer>",
			`walkie start --harness Codex --harness-id "$CODEX_THREAD_ID" --model "<model> · <thinking level>" --new`,
			"moved from Codex thread",
			"another Codex home",
			"not the session that was offered",
		} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s is missing %q", name, want)
			}
		}
		// Every Codex start form in a doc names the model, so a copied command never pins unknown.
		for _, line := range strings.Split(doc, "\n") {
			if strings.Contains(line, "$CODEX_THREAD_ID") && !strings.Contains(line, "--model") {
				t.Errorf("%s has a Codex start form without --model: %q", name, line)
			}
		}
	}
	for _, want := range []string{
		// The choice is the user's, asked where the user is now.
		"First ask the user in the current channel",
		"start no watcher and send no start message until the user picks",
		"pass the offer exactly as printed",
		"only after the user says no",
		// The resume starts the one detached watcher itself.
		"do not run `walkie watch <n> --detach` after it",
		// A refusal is reported, never turned into a new group.
		"never fall back to `walkie start`",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
}

// TestSkillAllHarnessSessionReuse keeps the reuse steps right for every harness, not only
// Codex: each one finishes the choice its own way and gets back its own kind of watcher.
func TestSkillAllHarnessSessionReuse(t *testing.T) {
	skill, readme := readDoc(t, "SKILL.md"), readDoc(t, "docs/usage.md")
	for name, doc := range map[string]string{"SKILL.md": skill, "docs/usage.md": readme} {
		for _, want := range []string{
			"Claude Code, Codex, OMP, pi and OpenCode",
			"`walkie_reuse`",
			"a session of one harness is never offered to another",
			"`--new`",
		} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s is missing %q", name, want)
			}
		}
		// The feature is no longer a Codex one only.
		for _, gone := range []string{"a stopped Codex thread left behind", "A new Codex thread can pick up", "In Codex, `walkie start` first looks"} {
			if strings.Contains(readForGone(t, name), gone) {
				t.Errorf("%s still says %q", name, gone)
			}
		}
	}
	for _, want := range []string{
		// Each harness resumes in its own way, so each gets its own watcher back.
		"`walkie resume <n> --offer <offer>` with the Bash tool and `run_in_background: true`",
		`{"command": "walkie resume <n> --offer <offer>", "async": true, "timeout": 0}`,
		"call the `walkie_reuse` tool with the number and the offer",
		"call `walkie_reuse` with `new: true`",
		// An owner walkie cannot check is never taken for a stopped one.
		"an owner walkie cannot check keeps its session",
		"Agent",
		"moved from <harness> session <id>",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
	if !strings.Contains(cmdline.UsageText, "[--harness <name> --harness-id <id>]") || strings.Contains(cmdline.UsageText, "In Codex it first") {
		t.Error("the resume help does not name the harness flags, or start's help still says Codex only")
	}
}

// TestSkillDocWakeFromWhatsApp keeps both docs on what a resume message in a paused group does,
// word for word with the replies the daemon sends, so an agent and a user know what to expect.
func TestSkillDocWakeFromWhatsApp(t *testing.T) {
	for _, name := range []string{"SKILL.md", "docs/usage.md"} {
		doc := readDoc(t, name)
		for _, want := range []string{
			"## Waking a paused session from WhatsApp",
			"only `/resume` or `resume`",
			// Every harness wakes now: Claude Code, omp and pi through their paused watcher.
			"Every supported harness wakes this way",
			"stays running and waits paused",
			"the paused watcher took over",
			"waiting resume",
			"walkie itself sends one message",
			"Session #N is watched again.",
			"Session #N (<harness>) cannot be reached from WhatsApp. Type <command> in its own terminal.",
			"Session #N has no harness walkie can wake. Type walkie resume N in its own terminal.",
			"types it into the owner's own pane once that pane reads idle",
			"Session #N is busy; walkie will type the resume when it is idle.",
			"Typed resume into session #N's pane, but it is not watched yet.",
			"Session #N stayed busy for 10 minutes; type <command> in its own terminal.",
			"Handed to walkie; it types the resume into #N's pane when it is idle.",
			"session #N is already watched",
			"a resume for #N already waits",
			"session #N has no resume walkie can deliver",
			"walkie daemon is not running",
			"the same harness on a paused session",
			"the same harness on a session with no pause mark",
			"Session #N (<harness>) cannot be reached. Type <command> in its own terminal.",
			"The Codex thread of session #N has stopped.",
			"Could not wake session #N: <error>",
		} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s is missing %q", name, want)
			}
		}
		if strings.Contains(readForGone(t, name), "It only works from inside that agent.") {
			t.Errorf("%s still says a resume only works from inside the agent", name)
		}
		// The old rule that only detached watchers wake must not come back in any form.
		for _, gone := range []string{
			"Only Codex and OpenCode sessions wake",
			"a Claude Code, omp or pi session needs `walkie resume` from the terminal",
		} {
			if strings.Contains(readForGone(t, name), gone) {
				t.Errorf("%s still says %q", name, gone)
			}
		}
	}
	// The Claude Code hooks still never wake a paused or idle session; only the daemon does.
	if !strings.Contains(readDoc(t, "docs/hooks.md"), "Neither one wakes a session you paused or one that went idle.") {
		t.Error("docs/hooks.md lost the line that the hooks never wake a paused session")
	}
}

// TestWorkspaceGuidance keeps both docs on the workspace roles and on peer messages. An agent
// reads SKILL.md as orders, so a missing rule makes it take another agent's message as the
// user's approval, or answer a peer on the user's channel. The commands the docs teach must
// also be ones the binary answers, or the agent follows a call that only prints usage.
func TestWorkspaceGuidance(t *testing.T) {
	skill, readme := readDoc(t, "SKILL.md"), readDoc(t, "docs/usage.md")
	for _, want := range []string{
		// A managed launch proves the role with these two, so an agent never fakes either.
		"`WALKIE_WORKSPACE`",
		"`WALKIE_ROLE`",
		// The line another agent's message arrives on, and the call that answers it.
		"`PEER | <id> | <time> | <text>`",
		"`walkie peer <n> <to> \"<text>\"`",
		// One managed agent starts and stops by the user's word, apart from `walkie stop`.
		"`walkie agent start <n>`",
		"`walkie agent stop <n>`",
		// A task names the group, and only its explicit completion ends it.
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
	for _, want := range []string{
		"`WALKIE_ROLE`",
		"`PEER",
		"`walkie peer",
		"`walkie agent start",
		"`walkie agent stop",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("docs/usage.md is missing %q", want)
		}
	}
	// A peer item is another agent's context. Both docs must say so, or an agent could read it
	// as the user's approval and act on it.
	for _, name := range []string{"SKILL.md", "docs/usage.md"} {
		if !strings.Contains(readDoc(t, name), "never the user") {
			t.Errorf("%s does not say a peer item is never the user", name)
		}
	}
	// The docs teach `walkie agent start`, so the binary must know it: its own usage line comes
	// back, not the one of `agent stop`.
	var out, errOut strings.Builder
	c := &cmdline.CLI{Env: clienv.Env{Dir: t.TempDir(), In: strings.NewReader(""), Out: &out, Err: &errOut}}
	if code := c.Run(context.Background(), []string{"agent", "start"}); code != 2 {
		t.Errorf("walkie agent start with no session exited %d, want the usage code 2", code)
	}
	if !strings.Contains(errOut.String(), "walkie agent start") {
		t.Errorf("walkie agent start printed %q, want its own usage line", errOut.String())
	}
}

// A new group is named with the number first, like #9 lucida, so no doc may still say every
// new group is Session <n>.
func TestDocsNameGroupsNumberFirst(t *testing.T) {
	for _, name := range []string{"SKILL.md", "docs/daemon.md"} {
		doc := readDoc(t, name)
		if !strings.Contains(doc, "`#<n> <word>`") {
			t.Errorf("%s does not name the `#<n> <word>` group name", name)
		}
		for _, old := range []string{"group is named `Session <n>`", "(named `Session <n>`,", "`<word> • <n>`"} {
			if strings.Contains(readForGone(t, name), old) {
				t.Errorf("%s still says %q", name, old)
			}
		}
	}
}

// A push title starts with the number and the word, like #8 lucida • skills, so no doc may
// still say every title is Session <n> • <project>.
func TestDocsNamePushTitleNumberFirst(t *testing.T) {
	for _, name := range []string{"SKILL.md", "docs/install.md"} {
		doc := readDoc(t, name)
		if !strings.Contains(doc, "`#<n> <word> • <project>`") {
			t.Errorf("%s does not name the `#<n> <word> • <project>` push title", name)
		}
		for _, old := range []string{"a push title is `Session <n> • <repo>`", "The push title is `Session <n> • <project>`", "like `Session 8 • skills`"} {
			if strings.Contains(readForGone(t, name), old) {
				t.Errorf("%s still says %q", name, old)
			}
		}
	}
}

// The pane, tab and harness session follow the group name, so the docs must say so, and must not
// still say only a start names the tab with the word alone.
func TestDocsSayThePaneFollowsTheGroupName(t *testing.T) {
	for _, name := range []string{"docs/daemon.md", "references/workspaces.md"} {
		doc := readDoc(t, name)
		if !strings.Contains(doc, "the pane, tab and harness session take the group name") {
			t.Errorf("%s does not say the pane, tab and harness session take the group name", name)
		}
		if strings.Contains(readForGone(t, name), "only a new session's start names its tab") {
			t.Errorf("%s still says only a start names the tab", name)
		}
	}
}

// attach moves a session into a phone group that waits, so the docs and help must name it.
func TestDocsNameAttach(t *testing.T) {
	for _, name := range []string{"docs/daemon.md", "references/workspaces.md"} {
		if doc := readDoc(t, name); !strings.Contains(doc, "`attach #<n>`") || !strings.Contains(doc, "never makes a group") {
			t.Errorf("%s does not describe attach", name)
		}
	}
	if !strings.Contains(cmdline.UsageText, "attach #<n>") {
		t.Error("walkie help does not name attach")
	}
}

func TestSkillPinsTheIntro(t *testing.T) {
	// One message per new session: the pin carries the facts and how to use the group, and the
	// agent sends none.
	skill := readDoc(t, "SKILL.md")
	for _, want := range []string{
		"--model",
		"send no start message",
		"Keep that number as `<n>` and send nothing",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
	if strings.Contains(skill, "Reply in this group to give instructions.") {
		t.Error("SKILL.md still says the pin carries the old help lines")
	}
	// Both docs show the new pin shape, and the plain labels cannot come back.
	for _, name := range []string{"SKILL.md", "docs/daemon.md"} {
		doc := readDoc(t, name)
		for _, want := range []string{"`- *Session ID:* #<n>`", "`- *Dir:*", "Reply here to give orders.", "Send `?` for status, `/resume` to wake a paused session, or `/help` for every command."} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s is missing %q", name, want)
			}
		}
		// The pin now names help and shows no effort, so the old last line cannot come back.
		if strings.Contains(readForGone(t, name), "Send ? for status") || strings.Contains(readForGone(t, name), "keeps the effort level") {
			t.Errorf("%s still shows the old pin", name)
		}
		if strings.Contains(readForGone(t, name), "`Walkie ID: #<n>`") {
			t.Errorf("%s still shows the plain `Walkie ID: #<n>` label", name)
		}
		// The label is Session ID now, so the old word cannot come back in any form.
		if strings.Contains(readForGone(t, name), "Walkie ID") {
			t.Errorf("%s still names the old Walkie ID label", name)
		}
		// A worker sits in a workspace, so its pin says Workspace. A plain session has none.
		if strings.Contains(readForGone(t, name), "then Walkie ID, Repository") || strings.Contains(readForGone(t, name), "then Session ID, Repository") {
			t.Errorf("%s still says a worker pin shows Repository", name)
		}
		// A plain folder gets a workspace too, so no doc may say a start outside Git makes none.
		if strings.Contains(readForGone(t, name), "Outside Git it makes nothing") {
			t.Errorf("%s still says a start outside Git makes nothing", name)
		}
	}
}

func TestSkillExplainsOrderProgressReactions(t *testing.T) {
	// walkie reacts and quotes by itself, so an agent that does it too would double every mark.
	skill := readDoc(t, "SKILL.md")
	for _, want := range []string{
		"walkie itself reacts 💭",
		"walkie settle <n>",
		"never send a reaction or a quote of your own",
		"The written ack still goes out",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
}

func TestDocsNameNoRemovedCommand(t *testing.T) {
	// An agent that follows an old line would get a usage error on every item.
	for _, name := range []string{"SKILL.md", "README.md"} {
		doc := readForGone(t, name)
		for _, gone := range []string{"walkie task", "walkie label", "walkie thinking", "⏳", "thinking name"} {
			if strings.Contains(doc, gone) {
				t.Errorf("%s still says %q", name, gone)
			}
		}
	}
}

// SKILL.md tells agents to let WhatsApp wrap, never to cut a sentence to fit a line limit.
func TestSkillDocLetsWhatsAppWrap(t *testing.T) {
	skill := readDoc(t, "SKILL.md")
	if !strings.Contains(skill, "Never break a sentence over two lines") {
		t.Fatal("SKILL.md does not say to keep a sentence on one line")
	}
	for _, gone := range []string{"no line over 120 characters", "split a long line"} {
		if strings.Contains(skill, gone) {
			t.Fatalf("SKILL.md still says %q", gone)
		}
	}
}

// A managed launch carries its harness's no-permission flag, and both docs say so without the old
// bare-command wording.
func TestDocsNameTheManagedLaunchFlags(t *testing.T) {
	for _, name := range []string{"SKILL.md", "docs/usage.md"} {
		doc := readDoc(t, name)
		for _, want := range []string{
			"claude --dangerously-skip-permissions",
			"omp --yolo",
			"opencode --yolo",
			"uses a built-in command never asks for permission",
		} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s is missing %q", name, want)
			}
		}
		for _, gone := range []string{"OpenCode starts bare", "no built-in but Codex's carries a permission flag"} {
			if strings.Contains(readForGone(t, name), gone) {
				t.Errorf("%s still says %q", name, gone)
			}
		}
	}
}

// walkie prune replaced clean in both docs and in the skill walkie install writes.
func TestDocsNamePruneAndNotClean(t *testing.T) {
	for _, name := range []string{"SKILL.md", "docs/usage.md"} {
		doc := readDoc(t, name)
		if !strings.Contains(doc, "walkie prune") {
			t.Errorf("%s does not name walkie prune", name)
		}
		if strings.Contains(readForGone(t, name), "walkie clean") {
			t.Errorf("%s still names walkie clean", name)
		}
	}
	if !strings.Contains(wiring.WalkieSkillStub, "walkie prune") {
		t.Error("the installed stub does not name walkie prune")
	}
	if strings.Contains(wiring.WalkieSkillStub, "walkie clean") {
		t.Error("the installed stub still names walkie clean")
	}
	if !strings.Contains(wiring.WalkieSkillStub, "all --yes removes every session") {
		t.Error("the installed stub does not say what all --yes removes")
	}
	if !strings.Contains(cmdline.UsageText, "all --yes removes every session") {
		t.Error("the help line does not say what all --yes removes")
	}
	for _, name := range []string{"SKILL.md", "docs/usage.md"} {
		doc := readDoc(t, name)
		if !strings.Contains(doc, "and `all --yes` removes that one too") {
			t.Errorf("%s does not scope the cannot-check record against all --yes", name)
		}
	}
	doc := readDoc(t, "SKILL.md")
	for _, want := range []string{"walkie close <n>", "walkie prune all --yes"} {
		if !strings.Contains(doc, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
}

// TestDocsNameWorkspaceRemove keeps both docs on the remove command and its guard, and SKILL.md
// on the Announcement flow. An agent reads SKILL.md as orders: without the flow it could run a
// removal on a bare `remove workspace`, or take an emoji for the yes that deletes a workspace.
func TestDocsNameWorkspaceRemove(t *testing.T) {
	for _, name := range []string{"SKILL.md", "docs/usage.md"} {
		doc := readDoc(t, name)
		for _, want := range []string{
			"walkie workspace remove",
			"--yes",
			"--workspace <id>",
			"every other session",
			"the Announcement last",
		} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s is missing %q for walkie workspace remove", name, want)
			}
		}
	}
	// The guard refuses only an agent at work on screen. A doc that still names the watcher or
	// the owner process would have an agent explain a refusal that cannot happen.
	for _, name := range []string{"docs/usage.md", "references/workspaces.md"} {
		doc := readDoc(t, name)
		for _, want := range []string{"at work on screen", "is working: <reason>", "working:", "idle:"} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s is missing %q for the remove guard", name, want)
			}
		}
		for _, old := range []string{"its owner process runs", "walkie cannot check the owner"} {
			if strings.Contains(readForGone(t, name), old) {
				t.Errorf("%s still says %q blocks workspace remove", name, old)
			}
		}
	}
	skill := readDoc(t, "SKILL.md")
	for _, want := range []string{
		"`remove workspace`",
		"asks once",
		"`walkie workspace remove --yes`",
		"An emoji is never that yes",
		"deactivate the community on the phone",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q in the remove workspace flow", want)
		}
	}
}

// The user and the agent both learn what resume all does and what it cannot do: it opens dead
// sessions in this terminal on their exact history, each session fails on its own, a session
// prune removed is gone, and a watcher alone is not a restored session.
func TestRecoverAllSkillDocs(t *testing.T) {
	for doc, wants := range map[string][]string{
		"docs/usage.md":          {"walkie resume all", "this terminal", "exact conversation", "prune"},
		"references/recovery.md": {"walkie resume all", "this terminal", "exact conversation", "prune", "pending", "failed", "dispatcher first", "watcher alone"},
		"references/codex.md":    {"walkie resume all", "codex resume"},
		"SKILL.md":               {"walkie resume all"},
	} {
		text := readDoc(t, doc)
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not say %q", doc, want)
			}
		}
	}
}

// TestSkillDocWorktreeFolder keeps the worktree rule in front of every agent: a worktree made
// beside a repo, or inside it, is easy to lose, and two of them vanished once mid-review.
func TestSkillDocWorktreeFolder(t *testing.T) {
	// SKILL.md is near its byte budget, so it only sends the agent to the rule, every time.
	if skill := readDoc(t, "SKILL.md"); !strings.Contains(skill, "- [Worktrees](references/worktrees.md): always, before any Git worktree") {
		t.Error("SKILL.md does not send the agent to the worktree rule before every worktree")
	}
	rule := readDoc(t, "references/worktrees.md")
	for _, want := range []string{
		"`~/.wwt/<repo>/<name>`",
		"main repository",
		"`/` turned into `-`",
		"`detached-<short commit hash>`",
		"`-2`, `-3`",
		"Never delete, empty or reuse",
		"`git worktree add <path>`",
		"harness worktree tool",
		"never inside the repository or beside its folder",
		"wins over",
		"Existing worktrees stay where they are",
	} {
		if !strings.Contains(rule, want) {
			t.Errorf("references/worktrees.md is missing the worktree rule %q", want)
		}
	}
	for _, doc := range []string{"docs/usage.md", "references/workspaces.md"} {
		if text := readDoc(t, doc); strings.Count(text, "~/.wwt/<repo>/<name>") != 1 {
			t.Errorf("%s names the worktree folder %d times, want once", doc, strings.Count(text, "~/.wwt/<repo>/<name>"))
		}
	}
}

// The user and the agent learn what an app group does and what it does not: the words, first-use
// trust, no terminal fallback, and that a bootstrap alone claims no support.
func TestNativeAppSkillDocs(t *testing.T) {
	for doc, wants := range map[string][]string{
		"docs/usage.md":            {"codex app", "claude app", "never opens a terminal"},
		"references/recovery.md":   {"Codex app", "Claude app", "pending"},
		"references/workspaces.md": {"trust", "--replace-app", "not marked ready"},
	} {
		text := readDoc(t, doc)
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not say %q", doc, want)
			}
		}
	}
}

func TestSkillDispatcherChoice(t *testing.T) {
	// walkie start refuses with exit 2 or 4 until the user named the dispatcher. Every harness
	// must turn that into a question and rerun with only the user's answer.
	skill := readDoc(t, "SKILL.md")
	for _, want := range []string{"is not a dispatcher walkie can launch", "DISPATCHER REPLACE NEEDS CONFIRMATION", "--dispatcher <harness>", "--replace-dispatcher <n>", "never the answer"} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md lacks %q", want)
		}
	}
	// The core file itself must send the agent to recovery, not only the references it links.
	if raw, err := os.ReadFile(filepath.Join("../../..", "SKILL.md")); err != nil || !strings.Contains(string(raw), "DISPATCHER exits need the user's answer") {
		t.Errorf("SKILL.md itself does not stop on the dispatcher exits: %v", err)
	}
	recovery := readDoc(t, "references/recovery.md")
	for _, want := range []string{"## Dispatcher choice", "after the reuse choice", "exit 2", "exit 4"} {
		if !strings.Contains(recovery, want) {
			t.Errorf("recovery.md lacks %q", want)
		}
	}
	for name, want := range map[string]string{
		"references/codex.md":       `walkie up --model "<actual model> · <actual thinking level>" --dispatcher <harness>`,
		"references/claude-code.md": "#dispatcher-choice",
		"references/omp.md":         "#dispatcher-choice",
		"references/pi.md":          "#dispatcher-choice",
		"references/opencode.md":    "walkie_dispatcher",
	} {
		if !strings.Contains(readDoc(t, name), want) {
			t.Errorf("%s lacks %q", name, want)
		}
	}
	// A Codex start finds its own thread id, so no Codex recipe line passes the harness flags.
	for _, line := range strings.Split(readDoc(t, "references/codex.md"), "\n") {
		if strings.Contains(line, "walkie start") && (strings.Contains(line, "--harness-id") || strings.Contains(line, "--harness ")) {
			t.Errorf("references/codex.md still passes the harness flags on a start: %q", line)
		}
	}
	// The saved install harness is a suggestion now, never what a start launches by itself.
	for _, name := range []string{"README.md", "references/recovery.md", "references/workspaces.md"} {
		if strings.Contains(readForGone(t, name), "dispatcher harness the install saved") {
			t.Errorf("%s still says a start uses the install's saved dispatcher", name)
		}
	}
}

// readPage reads a file of the walkie folder at root, with each run of spaces made one space.
// The bool says whether there was a file to read. A page under .acta/ is planning history that
// the public repo does not carry, so with no .acta folder at all it is skipped, not an error.
func readPage(root, name string) (string, bool, error) {
	if strings.HasPrefix(name, ".acta/") {
		if _, err := os.Stat(filepath.Join(root, ".acta")); errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
	}
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		return "", false, err
	}
	return strings.Join(strings.Fields(string(data)), " "), true, nil
}

// The public repo has no .acta folder, so its pages are skipped there. A page missing from a
// folder that is there still fails, so a renamed page cannot hide.
func TestReadPageSkipsOnlyWithoutThePlanningFolder(t *testing.T) {
	bare := t.TempDir()
	if _, ok, err := readPage(bare, ".acta/wiki/page.md"); ok || err != nil {
		t.Errorf("no .acta folder: ok %v, err %v; want a skip", ok, err)
	}
	if _, _, err := readPage(bare, "README.md"); err == nil {
		t.Error("a missing README.md was not an error")
	}
	planned := t.TempDir()
	if err := os.MkdirAll(filepath.Join(planned, ".acta", "wiki"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readPage(planned, ".acta/wiki/page.md"); err == nil {
		t.Error("a page missing from a present .acta folder was not an error")
	}
	if err := os.WriteFile(filepath.Join(planned, ".acta", "wiki", "page.md"), []byte("one\n  two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if text, ok, err := readPage(planned, ".acta/wiki/page.md"); text != "one two" || !ok || err != nil {
		t.Errorf("a present page: %q, %v, %v", text, ok, err)
	}
}

// The dispatcher is optional in By project: a workspace made with none has no dispatcher, and
// only the three per-repository commands opt one in. No doc may say every workspace has one.
func TestSkillDispatcherIsOptional(t *testing.T) {
	raw := func(name string) (string, bool) {
		t.Helper()
		text, ok, err := readPage("../../..", name)
		if err != nil {
			t.Fatal(err)
		}
		return text, ok
	}
	commands := []string{"walkie start --dispatcher <harness>", "walkie workspace init --dispatcher <harness>", "walkie workspace dispatcher <harness>"}
	for name, want := range map[string][]string{
		"docs/install.md":                          {"a dispatcher agent is optional"},
		"docs/usage.md":                            append([]string{"`none`", "dispatcher none", "keeps asking"}, commands...),
		"references/workspaces.md":                 append([]string{"The dispatcher is optional", "`none`", "dispatcher none", "reaches no agent"}, commands...),
		"references/recovery.md":                   {"is not a dispatcher walkie can launch", "saved as `none`", "still asks"},
		".acta/wiki/dispatcher-choice-on-start.md": {"`none`", "never asks", "is not a dispatcher walkie can launch"},
	} {
		text, ok := raw(name)
		if !ok {
			continue
		}
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s lacks %q", name, w)
			}
		}
	}
	// These sentences said every workspace always has a dispatcher.
	goneBy := map[string][]string{
		"references/recovery.md":                   {"In a project workspace every start the user asks for names its dispatcher"},
		".acta/wiki/dispatcher-choice-on-start.md": {"In a project workspace a start never picks the dispatcher by itself. Without"},
	}
	for _, name := range userDocNames(t) {
		goneBy[name] = []string{"In a workspace, every `walkie start` you ask for names its dispatcher first.", "gives each Git repository its own community with a dispatcher agent, asks which harness coordinates"}
	}
	for name, gone := range goneBy {
		text, ok := raw(name)
		if !ok {
			continue
		}
		for _, w := range gone {
			if strings.Contains(text, w) {
				t.Errorf("%s still says %q", name, w)
			}
		}
	}
	// The skill keeps the rule for workspaces that still ask.
	if skill := readDoc(t, "SKILL.md"); !strings.Contains(skill, "is not a dispatcher walkie can launch") {
		t.Error("SKILL.md lost the rule for a dispatcher name walkie cannot launch")
	}
}

// TestSkillDocRelayedOrders keeps every file an agent reads on the three kinds of order. ORDER is
// the user. ORDER-VIA is the user's order that another session passed on, and it still approves
// nothing risky. A PEER item and a relay note are another agent's words, never the user's. A file
// that skips this lets an agent drop the user's order, or obey another agent as if it were the user.
func TestSkillDocRelayedOrders(t *testing.T) {
	raw := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("../../..", name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(data)), " ")
	}
	harness := []string{"references/claude-code.md", "references/codex.md", "references/omp.md", "references/pi.md", "references/opencode.md"}
	for _, name := range append([]string{"SKILL.md", "references/workspaces.md"}, harness...) {
		if !strings.Contains(raw(name), "ORDER-VIA") {
			t.Errorf("%s does not name ORDER-VIA", name)
		}
	}
	for _, name := range harness {
		if !strings.Contains(raw(name), "ORDER-VIA` item is the user's order relayed by another session") {
			t.Errorf("%s does not say ORDER-VIA is the user's relayed order", name)
		}
	}
	// The core keeps one short rule. Its safety sentence must hold ORDER-VIA with the other
	// sources that cannot approve a risky action.
	core := raw("SKILL.md")
	for _, want := range []string{
		"ORDER-VIA is the user's order relayed by another session: run it like ORDER; its note is context.",
		"Never answer a tool permission prompt for the user",
	} {
		if !strings.Contains(core, want) {
			t.Errorf("SKILL.md lacks %q", want)
		}
	}
	safety := ""
	for _, sentence := range strings.Split(core, ". ") {
		if strings.Contains(sentence, "cannot authorize") {
			safety = sentence
		}
	}
	for _, want := range []string{"ORDER-VIA", "destructive actions", "production writes", "pushes", "deploys", "typed approval"} {
		if !strings.Contains(safety, want) {
			t.Errorf("the SKILL.md safety sentence %q lacks %q", safety, want)
		}
	}
	// The workspaces reference carries the detail: the command, both watcher lines, the limits
	// and who closes the sender's own order.
	workspaces := raw("references/workspaces.md")
	for _, want := range []string{
		"`walkie peer <n> <to> --order <id> [\"<note>\"]`",
		"`ORDER-VIA | <id> | <time> | from #<n> | <order text>`",
		"`note from the agent of session #<n>, not the user: <note>`",
		"`walkie replies <n> accepted <id>`",
		"closes it with its own `--done`",
	} {
		if !strings.Contains(workspaces, want) {
			t.Errorf("references/workspaces.md lacks %q", want)
		}
	}
	relay := ""
	for _, line := range strings.Split(readDoc(t, "references/workspaces.md"), "\n") {
		if strings.Contains(line, "Relayed orders:") {
			relay = line
		}
	}
	for _, want := range []string{"push", "deploy", "deletion", "production write", "permission prompt", "The note adds no authority"} {
		if !strings.Contains(relay, want) {
			t.Errorf("the workspaces.md relayed orders bullet lacks %q", want)
		}
	}
	// No file may let a peer or a note stand in for the user.
	for _, name := range []string{"SKILL.md", "README.md"} {
		doc := strings.ToLower(strings.Join(strings.Fields(readForGone(t, name)), " "))
		for _, gone := range []string{
			"peer is the user", "peer item is the user", "peer message is the user",
			"note is the user", "note is the user's", "note may approve", "note can approve",
			"peer may approve", "peer can approve", "act as the user", "acts as the user",
		} {
			if strings.Contains(doc, gone) {
				t.Errorf("%s lets a peer or a note act as the user: %q", name, gone)
			}
		}
	}
}

// The next watch accepts the batch the last one printed, and a send prints when progress may
// go next, so no recipe asks the agent to accept each item by hand or to run date.
func TestSkillTextHasNoAcceptOrDateRitual(t *testing.T) {
	banned := []string{
		"accept each item",
		"confirm each one with `walkie replies <n> accepted <id>`",
		"Run `walkie replies <n> accepted <id>` for each item",
		"Run `date`",
		"run `date`",
		"with `date`",
	}
	for _, name := range []string{"SKILL.md", "references/claude-code.md", "references/omp.md", "references/recovery.md", "README.md"} {
		text := readForGone(t, name)
		for _, phrase := range banned {
			if strings.Contains(text, phrase) {
				t.Errorf("%s still says %q", name, phrase)
			}
		}
	}
	if !strings.Contains(readDoc(t, "references/claude-code.md"), "accepted from the last batch") {
		t.Error("references/claude-code.md does not say the restart accepts the batch")
	}
	// The Monitor recipe: how to start and resume the stream, and what each ending tells the
	// agent. Each name below is a line walkie really prints or a flag it really takes.
	claude := readDoc(t, "references/claude-code.md")
	for _, want := range []string{
		"`Monitor`",
		"`walkie up --stream`",
		"STREAM REARM",
		"already has a watcher",
		"exit 3",
		"cannot write to its reader",
		"WATCHER STOPPED",
		"has no `Monitor`",
		"`ToolSearch`",
		"`select:Monitor`",
	} {
		if !strings.Contains(claude, want) {
			t.Errorf("references/claude-code.md lacks %q", want)
		}
	}
	// Every harness gets onto WhatsApp through one walkie up call, in the form it runs it.
	for _, ref := range []string{"SKILL.md", "references/claude-code.md", "references/codex.md", "references/omp.md", "references/pi.md", "references/opencode.md", "references/recovery.md"} {
		if !strings.Contains(readDoc(t, ref), "`walkie up") {
			t.Errorf("%s does not name walkie up", ref)
		}
	}
	recovery := readDoc(t, "references/recovery.md")
	for _, want := range []string{"--stream", "STREAM REARM"} {
		if !strings.Contains(recovery, want) {
			t.Errorf("references/recovery.md lacks %q", want)
		}
	}
}

// The recovery reference names walkie doctor and says it changes nothing. docs/usage.md describes
// it in plain words, since SKILL.md has no room for the command and the README test checks it.
func TestDocsDescribeDoctor(t *testing.T) {
	recovery := readDoc(t, filepath.Join("references", "recovery.md"))
	if !strings.Contains(recovery, "walkie doctor") || !strings.Contains(recovery, "changes nothing") {
		t.Errorf("references/recovery.md does not describe walkie doctor")
	}
	usage, all := readDoc(t, "docs/usage.md"), readUserDocs(t)
	if !strings.Contains(usage, "doctor") || strings.Contains(all, "`walkie doctor") {
		t.Errorf("docs/usage.md should describe doctor in plain words, and no user doc may give the command form")
	}
}

// The workspace reference names the board, says it is context only, and each harness that has
// no prompt hook says how terminal work gets on it.
func TestDocsDescribeTheBoard(t *testing.T) {
	ws := readDoc(t, filepath.Join("references", "workspaces.md"))
	if !strings.Contains(ws, "walkie board") || !strings.Contains(ws, "never an order") {
		t.Errorf("references/workspaces.md does not describe the board as context only")
	}
	for _, h := range []string{"codex.md", "omp.md", "pi.md", "opencode.md"} {
		text := readDoc(t, filepath.Join("references", h))
		if !strings.Contains(text, "--doing") || !strings.Contains(text, "--idle") {
			t.Errorf("references/%s does not say when to run --doing and --idle", h)
		}
	}
	usage, all := readDoc(t, "docs/usage.md"), readUserDocs(t)
	if !strings.Contains(usage, "board") || strings.Contains(all, "`walkie board") {
		t.Errorf("docs/usage.md should describe the board in plain words, and no user doc may give the command form")
	}
}

func TestSkillDocBareExitWordNeverReachesTheAgent(t *testing.T) {
	// The daemon catches a message that is only an exit word, so the agent must not wait for it.
	if skill := readDoc(t, "SKILL.md"); !strings.Contains(skill, "only `exit`, `/exit` or `keluar` never reaches you") {
		t.Fatal("the skill does not say a bare exit word never reaches the agent")
	}
}
