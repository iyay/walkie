package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"walkie/internal/brief"
	"walkie/internal/platform"
	"walkie/internal/workspaces"
)

// SideQuestion is one /btw: the Claude Code conversation to copy, the folder and PATH its session
// started with, and what the user asked.
type SideQuestion struct {
	ID, Dir, Path, Question string
}

// ErrNoClaude says the session's PATH holds no claude, so no copy can run.
var ErrNoClaude = errors.New("claude is not on this session's PATH")

// sideQuestionIntro stands before every question. Without it the copy reads the question as the
// next order and goes on with the agent's task.
const sideQuestionIntro = "Side question from the user, sent from their phone. You are a copy of this conversation: " +
	"the main agent keeps working and sees neither this question nor your answer. Answer only the question below. " +
	"Use what this conversation already says. Read project files only when that is not enough; only Read, Grep and Glob work. " +
	"Do not go on with the task and do not promise work. Your reply text is sent to WhatsApp as it is, so do not use walkie. " +
	"Write in the language of the question, short and plain, with no heading and no table. The question:"

// readOnlyHook refuses every tool that does more than read. dontAsk alone still lets Claude Code
// run shell commands it counts as safe. A flag that takes the tools away would change the tool
// list, and then Claude pays for the whole conversation again instead of reading its cache.
const readOnlyHook = `{"hooks":{"PreToolUse":[{"matcher":"^(?!(Read|Grep|Glob)$)","hooks":[{"type":"command","command":"echo A side question may only read project files. >&2; exit 2"}]}]}}`

// sideQuestionWaitDelay is how long a finished or killed copy gets to let go of its pipes.
const sideQuestionWaitDelay = 2 * time.Second

// AskCopy answers a side question from a copy of the conversation. The copy may only read, and it
// leaves no transcript, so the agent never notices. An error is one short line for the user; the
// whole output goes to the log. When ctx ends, the copy and its children are killed.
func AskCopy(ctx context.Context, q SideQuestion) (string, error) {
	// exec looks only at the daemon's own PATH, which can lack the folder claude is in.
	program, ok := platform.FindOnPath("claude", q.Path)
	if !ok {
		return "", ErrNoClaude
	}
	// The copy may read all of the folder it runs in. An unset one would be the daemon's own,
	// which can be /.
	if info, err := os.Stat(q.Dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("walkie cannot find this session's folder %q", q.Dir)
	}
	cmd := exec.CommandContext(ctx, program, sideQuestionArgs(q, workspaces.Worktrees(ctx, q.Dir))...)
	cmd.Dir = q.Dir
	cmd.Env = append(slices.DeleteFunc(withoutSessionVars(os.Environ()), func(kv string) bool {
		return strings.HasPrefix(kv, "WALKIE_")
	}), "PATH="+q.Path)
	// A group of its own lets one signal reach the servers and shells claude starts too.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	endAll := func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Cancel = endAll
	cmd.WaitDelay = sideQuestionWaitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if cmd.Process != nil {
		// The daemon runs for weeks, so nothing claude left behind may stay. It is no error that
		// most of the time nothing is there to end.
		_ = endAll()
	}
	// ErrWaitDelay means claude ended well and only something it left behind held the pipes.
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	var reply struct {
		IsError bool   `json:"is_error"`
		Result  string `json:"result"`
	}
	// Output that is not the JSON leaves the result empty, which is a failure below.
	_ = json.Unmarshal(stdout.Bytes(), &reply)
	answer := strings.TrimSpace(reply.Result)
	if err == nil && !reply.IsError && answer != "" {
		return answer, nil
	}
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	fmt.Fprintf(os.Stderr, "walkie: side question: %v\n%s\n%s\n", err, stdout.String(), stderr.String())
	return "", whyNoAnswer(answer, stderr.String(), err)
}

// whyNoAnswer is one line for the user about a copy that ended without an answer: what it put
// where the answer goes, else its last words on stderr, else why it never started.
func whyNoAnswer(answer, stderr string, err error) error {
	// Warnings come first on stderr and the reason it stopped comes last.
	complaint := strings.TrimSpace(stderr)
	said := []string{answer, complaint[strings.LastIndex(complaint, "\n")+1:]}
	// "exit status 1" tells the user nothing, but a copy that never started has its reason here.
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		said = append(said, err.Error())
	}
	for _, reason := range said {
		if reason != "" {
			return errors.New(brief.Line(reason))
		}
	}
	return errors.New("it gave no answer")
}

// sideQuestionArgs is the whole command line. The question is one argument after --, so no text
// in it can become a flag. trees are the folders outside q.Dir the copy may read.
func sideQuestionArgs(q SideQuestion, trees []string) []string {
	args := []string{
		"-p", "--resume", q.ID, "--fork-session", "--no-session-persistence", "--output-format", "json",
		// No settings of the user: their hooks would act for the real session, and their allow
		// rules would let the copy do more than read.
		"--setting-sources", "", "--permission-mode", "dontAsk", "--settings", readOnlyHook,
	}
	for _, tree := range trees {
		args = append(args, "--add-dir", tree)
	}
	// claude attaches the file an @path in the prompt names, and no hook or permission sees it. With
	// a space after it the @ names nothing, and the copy has to ask for the file with Read.
	question := strings.ReplaceAll(q.Question, "@", "@ ")
	return append(args, "--", sideQuestionIntro+"\n\n"+question)
}
