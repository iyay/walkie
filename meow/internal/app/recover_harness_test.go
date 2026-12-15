package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/launcher"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

const recoverToken = "a1b2c3d4e5f6a7b8a1b2c3d4e5f6a7b8"

// recoverRig is one saved session after a restart: its records, a fake home with the harness's
// history, and a folder of fake harness programs that is the session's recorded PATH.
type recoverRig struct {
	state, home, bin, project string
	c                         *cli
}

func newRecoverRig(t *testing.T) *recoverRig {
	t.Helper()
	r := &recoverRig{state: t.TempDir(), home: t.TempDir(), bin: t.TempDir(), project: t.TempDir()}
	t.Setenv("HOME", r.home)
	r.c = &cli{Env: clienv.Env{Dir: r.state}}
	for _, program := range []string{"claude", "codex", "omp", "pi", "opencode"} {
		if err := os.WriteFile(filepath.Join(r.bin, program), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// session saves session n as the harness left it: name, id, folder and PATH.
func (r *recoverRig) session(t *testing.T, n int, harness, id string) string {
	t.Helper()
	d := r.c.SessionDir(n)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"harness": harness, "harness-id": id, "start-dir": r.project, "path": r.bin,
		"group": "120363@g.us", workspaces.File: "ws_a1b2c3d4e5f6a7b8", statedir.RoleFile: "worker",
	} {
		if err := statedir.WriteFile(filepath.Join(d, name), data+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// history writes the file a harness keeps a conversation in, at the place the harness reads it.
func (r *recoverRig) history(t *testing.T, path string) {
	t.Helper()
	full := filepath.Join(r.home, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeOpencodeAPI answers the OpenCode API from a map of "METHOD path" to output, and logs each call.
func fakeOpencodeAPI(t *testing.T, answers map[string]string) *[]string {
	t.Helper()
	var calls []string
	old := launcher.OpencodeAPI
	t.Cleanup(func() { launcher.OpencodeAPI = old })
	launcher.OpencodeAPI = func(_ context.Context, _, _ string, argv []string) (string, error) {
		key := strings.Join(argv[:min(2, len(argv))], " ")
		calls = append(calls, key)
		out, ok := answers[key]
		if !ok {
			return "", errors.New("opencode api: no such session")
		}
		return out, nil
	}
	return &calls
}

const (
	recClaudeID = "5c3281c0-1b0b-4ca0-a290-f59712f1b04b"
	recCodexID  = "01a1a655-454b-7a10-8a62-5f415b5b9fd0"
	recOmpID    = "01a1abea-cb23-728a-821f-1104f47b22fb"
	recPiID     = "01a0a274-e1be-7405-9e29-08b04535ab59"
	recOcID     = "ses_2Hk9xQ"
)

// Each harness comes back on its own exact resume form, in the saved folder, with the saved PATH
// and the claim the integration must see, and with the managed launch's no-permission flag.
func TestRecoverHarnessSpecResumesTheExactConversation(t *testing.T) {
	cases := []struct {
		harness, id, history string
		argv                 []string
	}{
		{"Claude Code", recClaudeID, ".claude/projects/-work/" + recClaudeID + ".jsonl", []string{"claude", "--dangerously-skip-permissions", "--resume", recClaudeID, "/walkie resume 6"}},
		{"Codex", recCodexID, "codex-home/sessions/2026/11/04/rollout-2026-11-04T18-32-48-" + recCodexID + ".jsonl", []string{"codex", "--yolo", "resume", recCodexID}},
		{"OMP", recOmpID, ".omp/agent/sessions/-work-/2026-11-05T13-34-13-795Z_" + recOmpID + ".jsonl", []string{"omp", "--yolo", "--resume=" + recOmpID}},
		{"pi", recPiID, ".pi/agent/sessions/-work-/2026-09-15T00-26-04-095Z_" + recPiID + ".jsonl", []string{"pi", "--session", recPiID}},
		{"OpenCode", recOcID, "", []string{"opencode", "--yolo", "--session", recOcID}},
	}
	for _, tc := range cases {
		t.Run(tc.harness, func(t *testing.T) {
			r := newRecoverRig(t)
			d := r.session(t, 6, tc.harness, tc.id)
			if tc.history != "" {
				r.history(t, tc.history)
			}
			codexHome := filepath.Join(r.home, "codex-home")
			if tc.harness == "Codex" {
				statedir.WriteFile(filepath.Join(d, "codex-home"), codexHome+"\n")
			}
			calls := fakeOpencodeAPI(t, map[string]string{"GET /api/session/" + recOcID: `{"data":{"id":"` + recOcID + `"}}`})
			claim := resumeall.RecoveryClaim{Session: 6, Harness: tc.harness, HarnessID: tc.id, Token: recoverToken}
			spec, err := cmdline.RecoveryHarnessSpec(context.Background(), r.state, 6, claim)
			if err != nil {
				t.Fatalf("spec: %v", err)
			}
			want := slices.Clone(tc.argv)
			want[0] = filepath.Join(r.bin, want[0])
			if !slices.Equal(spec.Argv, want) {
				t.Fatalf("argv %q, want %q", spec.Argv, want)
			}
			if spec.Dir != r.project {
				t.Fatalf("dir %q, want %q", spec.Dir, r.project)
			}
			for key, value := range map[string]string{"PATH": r.bin, launcher.RecoveryEnv: "6:" + recoverToken, "WALKIE_HARNESS": tc.harness} {
				if spec.Env[key] != value {
					t.Fatalf("env %s = %q, want %q", key, spec.Env[key], value)
				}
			}
			if tc.harness == "Codex" && spec.Env["CODEX_HOME"] != codexHome {
				t.Fatalf("CODEX_HOME %q, want %q", spec.Env["CODEX_HOME"], codexHome)
			}
			// A launch token would let the resumed agent's own start take a new session.
			if _, ok := spec.Env["WALKIE_LAUNCH"]; ok {
				t.Fatalf("env carries WALKIE_LAUNCH: %v", spec.Env)
			}
			// OpenCode must pick the saved session, never ask for a new one.
			if slices.Contains(*calls, "POST /api/session") {
				t.Fatalf("opencode calls %q create a session", *calls)
			}
			if tc.harness == "OpenCode" {
				if !strings.Contains(launcher.OpencodeLaunchText(spec), `"`+launcher.RecoveryEnv+`":"6:`+recoverToken+`"`) {
					t.Fatalf("launch text %s carries no claim", launcher.OpencodeLaunchText(spec))
				}
			}
		})
	}
}

// Anything that could start a fresh conversation, or a program nobody chose, is refused with a
// reason, and OpenCode never creates a session on the way.
func TestRecoverHarnessSpecRefuses(t *testing.T) {
	good := resumeall.RecoveryClaim{Session: 6, Harness: "Claude Code", HarnessID: recClaudeID, Token: recoverToken}
	cases := map[string]struct {
		change func(t *testing.T, r *recoverRig, d string, claim *resumeall.RecoveryClaim)
		want   string
	}{
		"no exact resume for the harness": {func(t *testing.T, r *recoverRig, d string, claim *resumeall.RecoveryClaim) {
			statedir.WriteFile(filepath.Join(d, "harness"), "Agent\n")
			claim.Harness = "Agent"
		}, "cannot resume"},
		"no conversation id": {func(t *testing.T, r *recoverRig, d string, claim *resumeall.RecoveryClaim) {
			statedir.WriteFile(filepath.Join(d, "harness-id"), "\n")
			claim.HarnessID = ""
		}, "conversation id"},
		"shell characters in the id": {func(t *testing.T, r *recoverRig, d string, claim *resumeall.RecoveryClaim) {
			id := recClaudeID + ";touch x"
			statedir.WriteFile(filepath.Join(d, "harness-id"), id+"\n")
			claim.HarnessID = id
		}, "conversation id"},
		"no history": {func(t *testing.T, r *recoverRig, d string, claim *resumeall.RecoveryClaim) {
			os.RemoveAll(filepath.Join(r.home, ".claude"))
		}, "history"},
		"missing executable": {func(t *testing.T, r *recoverRig, d string, claim *resumeall.RecoveryClaim) {
			os.Remove(filepath.Join(r.bin, "claude"))
		}, "claude not found"},
		"missing folder": {func(t *testing.T, r *recoverRig, d string, claim *resumeall.RecoveryClaim) {
			statedir.WriteFile(filepath.Join(d, "start-dir"), filepath.Join(r.project, "gone")+"\n")
		}, "folder"},
		"relative folder": {func(t *testing.T, r *recoverRig, d string, claim *resumeall.RecoveryClaim) {
			statedir.WriteFile(filepath.Join(d, "start-dir"), "work\n")
		}, "folder"},
		"claim for another conversation": {func(t *testing.T, r *recoverRig, d string, claim *resumeall.RecoveryClaim) {
			claim.HarnessID = recCodexID
		}, "claim"},
		"claim for another session": {func(t *testing.T, r *recoverRig, d string, claim *resumeall.RecoveryClaim) {
			claim.Session = 7
		}, "claim"},
		"bad claim token": {func(t *testing.T, r *recoverRig, d string, claim *resumeall.RecoveryClaim) {
			claim.Token = "../x"
		}, "claim"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRecoverRig(t)
			d := r.session(t, 6, "Claude Code", recClaudeID)
			r.history(t, ".claude/projects/-work/"+recClaudeID+".jsonl")
			claim := good
			tc.change(t, r, d, &claim)
			_, err := cmdline.RecoveryHarnessSpec(context.Background(), r.state, 6, claim)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want one naming %q", err, tc.want)
			}
		})
	}
}

// OpenCode history is proved by its own API. A missing or different session is refused, and no
// request ever makes a new one.
func TestRecoverHarnessSpecRefusesOpencodeWithoutHistory(t *testing.T) {
	for name, answers := range map[string]map[string]string{
		"api refuses":       {},
		"another session":   {"GET /api/session/" + recOcID: `{"data":{"id":"ses_other"}}`},
		"unreadable answer": {"GET /api/session/" + recOcID: `not json`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRecoverRig(t)
			r.session(t, 6, "OpenCode", recOcID)
			calls := fakeOpencodeAPI(t, answers)
			claim := resumeall.RecoveryClaim{Session: 6, Harness: "OpenCode", HarnessID: recOcID, Token: recoverToken}
			_, err := cmdline.RecoveryHarnessSpec(context.Background(), r.state, 6, claim)
			if err == nil || !strings.Contains(err.Error(), "history") {
				t.Fatalf("error %v, want a history refusal", err)
			}
			if !slices.Equal(*calls, []string{"GET /api/session/" + recOcID}) {
				t.Fatalf("opencode calls %q, want only the lookup", *calls)
			}
		})
	}
}

// recoverHookFixture is a paused session with a saved claim, as a recovery launch leaves it.
func recoverHookFixture(t *testing.T, n int, harness, id string) (*cli, string) {
	t.Helper()
	c, dir := guardFixture(t, n, id)
	d := c.SessionDir(n)
	statedir.WriteFile(filepath.Join(d, "harness"), harness+"\n")
	statedir.WriteFile(filepath.Join(d, "stop"), "")
	if err := resumeall.SaveRecoveryClaim(d, resumeall.RecoveryClaim{Session: n, Harness: harness, HarnessID: id, Token: recoverToken}); err != nil {
		t.Fatal(err)
	}
	return c, dir
}

// A Claude Code conversation resumed by a recovery launch is told to run resume for its number,
// which clears the pause and starts the watcher, and the claim records that it came up.
func TestResumeHintRestoresARecoveredSession(t *testing.T) {
	c, dir := recoverHookFixture(t, 3, "Claude Code", "claude-abc")
	t.Setenv(launcher.RecoveryEnv, "3:"+recoverToken)
	code, out := runResumeHint(t, dir, `{"session_id":"claude-abc","source":"resume"}`)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"walkie resume 3", "run_in_background"} {
		if !strings.Contains(out, want) {
			t.Fatalf("hint %q does not contain %q", out, want)
		}
	}
	claim, err := resumeall.LoadRecoveryClaim(c.SessionDir(3))
	if err != nil || !claim.Registered {
		t.Fatalf("claim %+v, %v; want it registered", claim, err)
	}
	// The hint only reads: the pause stays until the agent runs resume.
	if _, err := os.Stat(filepath.Join(c.SessionDir(3), "stop")); err != nil {
		t.Fatalf("pause mark gone: %v", err)
	}
	// The claim is spent: a later resume of the same conversation gets the usual answer.
	if code, out := runResumeHint(t, dir, `{"session_id":"claude-abc","source":"resume"}`); code != 0 || out != "" {
		t.Fatalf("second hint: exit %d, output %q; want nothing for a paused session", code, out)
	}
}

// A claim the caller cannot prove is ignored: the hint stays as it was and nothing registers.
func TestResumeHintIgnoresAnUnprovedRecovery(t *testing.T) {
	cases := map[string]struct{ env, payload string }{
		"no claim in the env": {"", `{"session_id":"claude-abc","source":"resume"}`},
		"wrong token":         {"3:ffffffffffffffffffffffffffffffff", `{"session_id":"claude-abc","source":"resume"}`},
		"another session":     {"4:" + recoverToken, `{"session_id":"claude-abc","source":"resume"}`},
		"another id":          {"3:" + recoverToken, `{"session_id":"claude-other","source":"resume"}`},
		"not a resume":        {"3:" + recoverToken, `{"session_id":"claude-abc","source":"startup"}`},
		"bad env":             {"3:../../x", `{"session_id":"claude-abc","source":"resume"}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c, dir := recoverHookFixture(t, 3, "Claude Code", "claude-abc")
			t.Setenv(launcher.RecoveryEnv, tc.env)
			code, out := runResumeHint(t, dir, tc.payload)
			if code != 0 || out != "" {
				t.Fatalf("exit %d, output %q; want exit 0 and no output", code, out)
			}
			if claim, _ := resumeall.LoadRecoveryClaim(c.SessionDir(3)); claim.Registered {
				t.Fatal("claim registered from an unproved caller")
			}
		})
	}
}

// omp and pi ask watch-target. A proved claim answers resume with the number, even while
// paused, so the extension resumes it instead of waiting for a bind that never comes.
func TestRecoverHarnessWatchTargetAnswersResume(t *testing.T) {
	for _, harness := range []string{"OMP", "pi"} {
		t.Run(harness, func(t *testing.T) {
			c, dir := recoverHookFixture(t, 4, harness, "omp-xyz")
			t.Setenv(launcher.RecoveryEnv, "4:"+recoverToken)
			code, out, _ := runTestCLI(t, dir, "watch-target", "--harness-id", "omp-xyz")
			if code != 0 || out != "resume 4\n" {
				t.Fatalf("exit %d, output %q; want resume 4", code, out)
			}
			if claim, _ := resumeall.LoadRecoveryClaim(c.SessionDir(4)); !claim.Registered {
				t.Fatal("claim not registered")
			}
			// omp asks again after every turn. The claim is spent, so a pause the user sets
			// later is never undone by it.
			if code, out, _ := runTestCLI(t, dir, "watch-target", "--harness-id", "omp-xyz"); code != 0 || out != "" {
				t.Fatalf("second ask: exit %d, output %q; want nothing", code, out)
			}
		})
	}
}

// A session that a recovery claims keeps its exact conversation: a fallback agent's start
// cannot move it to a new one.
func TestBindLaunchedSessionRefusesARecoveryClaim(t *testing.T) {
	dir := boundSession(t)
	d := filepath.Join(dir, "sessions", "1")
	if err := resumeall.SaveRecoveryClaim(d, resumeall.RecoveryClaim{Session: 1, Harness: "Claude Code", HarnessID: "old", Token: recoverToken}); err != nil {
		t.Fatal(err)
	}
	startBound(t, dir, 101, "1")
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "harness-id")); got != "old" {
		t.Fatalf("session 1 moved to %q", got)
	}
}

func TestCodexCLIExitRecoveryLaunchUsesExclusiveMode(t *testing.T) {
	r := newRecoverRig(t)
	d := r.session(t, 1, "Codex", recCodexID)
	statedir.WriteFile(filepath.Join(d, "codex-home"), r.home)
	r.history(t, "sessions/2026/11/10/rollout-probe-"+recCodexID+".jsonl")
	old := launcher.CodexNoDaemonSupport
	launcher.CodexNoDaemonSupport = func(string) bool { return true }
	t.Cleanup(func() { launcher.CodexNoDaemonSupport = old })
	claim := resumeall.RecoveryClaim{Session: 1, Harness: "Codex", HarnessID: recCodexID, Token: recoverToken}
	spec, err := cmdline.RecoveryHarnessSpec(context.Background(), r.state, 1, claim)
	if err != nil || !slices.Contains(spec.Argv, "--no-daemon") || !slices.Contains(spec.Argv, recCodexID) || spec.Env["CODEX_HOME"] != r.home {
		t.Fatalf("resume %+v %v", spec, err)
	}
}

// A resume knows the session's word before it launches, so the new tab carries it at once. An
// old session with no word keeps the harness and number.
func TestRecoverHarnessSpecLabelsTheTabByName(t *testing.T) {
	for _, tc := range []struct{ name, want string }{{"lucida", "lucida"}, {"", "Claude Code #6"}} {
		r := newRecoverRig(t)
		d := r.session(t, 6, "Claude Code", recClaudeID)
		r.history(t, ".claude/projects/-work/"+recClaudeID+".jsonl")
		if tc.name != "" {
			statedir.WriteFile(filepath.Join(d, "name"), tc.name+"\n")
		}
		claim := resumeall.RecoveryClaim{Session: 6, Harness: "Claude Code", HarnessID: recClaudeID, Token: recoverToken}
		spec, err := cmdline.RecoveryHarnessSpec(context.Background(), r.state, 6, claim)
		if err != nil {
			t.Fatalf("spec: %v", err)
		}
		if spec.Label != tc.want {
			t.Fatalf("label %q, want %q", spec.Label, tc.want)
		}
	}
}

// A dispatcher from before it saved a start folder comes back in its workspace root; a worker
// with no start folder is never sent to a guessed one.
func TestRecoverHarnessSpecUsesTheRootForAnOldDispatcher(t *testing.T) {
	for _, role := range []string{"dispatcher", "worker"} {
		t.Run(role, func(t *testing.T) {
			r := newRecoverRig(t)
			d := r.session(t, 6, "Claude Code", recClaudeID)
			r.history(t, ".claude/projects/-work/"+recClaudeID+".jsonl")
			os.Remove(filepath.Join(d, "start-dir"))
			statedir.WriteFile(filepath.Join(d, statedir.RoleFile), role+"\n")
			if err := workspaces.SaveIn(r.state, workspaces.Workspace{ID: "ws_a1b2c3d4e5f6a7b8", Root: r.project, Name: "work", Kind: "dir"}); err != nil {
				t.Fatal(err)
			}
			claim := resumeall.RecoveryClaim{Session: 6, Harness: "Claude Code", HarnessID: recClaudeID, Token: recoverToken}
			spec, err := cmdline.RecoveryHarnessSpec(context.Background(), r.state, 6, claim)
			if role == "worker" {
				if err == nil || !strings.Contains(err.Error(), "folder") {
					t.Fatalf("spec %+v, err %v; want a folder refusal", spec, err)
				}
				return
			}
			if err != nil || spec.Dir != r.project {
				t.Fatalf("spec dir %q, err %v; want %q", spec.Dir, err, r.project)
			}
		})
	}
}
