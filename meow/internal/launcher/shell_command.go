package launcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"walkie/internal/platform"
)

// ShellCommand is one command the user sent from WhatsApp, with the folder and the PATH its
// session started with.
type ShellCommand struct {
	Text, Dir, Path string
	// Started hears the id of bash, which is the id of its process group too.
	Started func(pid int)
	// Grace is asked for when the command is cut and got SIGTERM. When it fires, what is left of the
	// command is killed.
	Grace func() <-chan time.Time

	outputWait time.Duration // shellOutputWait, or less in a test
}

// ShellResult is what a command left.
type ShellResult struct {
	// Output is the end of what it wrote, and Dropped how many lines came before that.
	Output  []byte
	Dropped int
	Exit    int
	Took    time.Duration
	// Cut is why the command was ended. It is nil when the command ended by itself.
	Cut error
}

// shellOutputMax is how much output is kept. A WhatsApp message holds far less, and a command
// that never stops writing must not fill the daemon's memory.
const shellOutputMax = 64 << 10

// shellOutputWait is how long the output may stay open after bash ended. A process that left the
// group can hold it for hours, and the user waits for the reply.
const shellOutputWait = time.Second

// groupPoll is how often a group that got SIGTERM is looked at.
const groupPoll = 20 * time.Millisecond

// RunShell runs one command in bash and returns once it and its whole process group ended. This
// is the one place where text from WhatsApp becomes shell text: the user typed it as a command.
// When ctx ends, the group gets SIGTERM, then SIGKILL. The error says why bash never ran.
func RunShell(ctx context.Context, c ShellCommand) (ShellResult, error) {
	// An unset folder would be the daemon's own, which can be /.
	if info, err := os.Stat(c.Dir); err != nil || !info.IsDir() {
		return ShellResult{}, fmt.Errorf("walkie cannot find this session's folder %q", c.Dir)
	}
	r, w, err := os.Pipe()
	if err != nil {
		return ShellResult{}, err
	}
	defer r.Close()
	cmd := shellCmd(c)
	// One pipe for both keeps the lines in the order they were written.
	cmd.Stdout, cmd.Stderr = w, w
	began := time.Now()
	err = cmd.Start()
	w.Close()
	if err != nil {
		return ShellResult{}, err
	}
	if c.Started != nil {
		c.Started(cmd.Process.Pid)
	}
	read := make(chan tail, 1)
	go func() { read <- readTail(r) }()

	got := ShellResult{Cut: waitShell(ctx, cmd, c.Grace)}
	got.Took, got.Exit = time.Since(began), exitCode(cmd.ProcessState)
	wait := c.outputWait
	if wait == 0 {
		wait = shellOutputWait
	}
	if err := r.SetReadDeadline(time.Now().Add(wait)); err != nil {
		r.Close() // The reader would wait for ever without a deadline.
	}
	out := <-read
	got.Output, got.Dropped = out.data, out.dropped
	return got, nil
}

// waitShell returns once bash and its group ended. The error is why ctx cut the command, and nil
// when it ended by itself.
func waitShell(ctx context.Context, cmd *exec.Cmd, grace func() <-chan time.Time) (cut error) {
	pid, ended := cmd.Process.Pid, make(chan struct{})
	go func() {
		// The caller reads how it ended from cmd.ProcessState.
		_ = cmd.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-ctx.Done():
		cut = context.Cause(ctx)
		EndGroup(pid, grace())
		<-ended
	}
	// Nothing the command left behind may stay. It is no error that most of the time nothing is
	// there to end.
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	return cut
}

// shellCmd is bash with the command as one argument. It runs as the user and never as an agent:
// the variables a harness gives its shells are left out, since the daemon can hold them from the
// shell that started it.
func shellCmd(c ShellCommand) *exec.Cmd {
	bash, ok := platform.FindOnPath("bash", c.Path)
	if !ok {
		bash = "/bin/bash"
	}
	// After -- no text can become a flag of bash.
	cmd := exec.Command(bash, "-c", "--", c.Text)
	cmd.Dir = c.Dir
	cmd.Env = slices.DeleteFunc(withoutSessionVars(os.Environ()), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return strings.HasPrefix(name, "WALKIE_") || slices.Contains(otherSessionVars, name)
	})
	if c.Path != "" {
		cmd.Env = append(cmd.Env, "PATH="+c.Path)
	}
	// A group of its own lets one signal reach everything the command starts.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

// otherSessionVars name the conversation of a Codex, OMP or pi agent, as terminals.SessionVars
// does for Claude Code.
var otherSessionVars = []string{"CODEX_THREAD_ID", "CODEX_SESSION_ID", "PI_SESSION_ID"}

// EndGroup asks a process group to end, and kills what is left of it once kill fires. bash can end
// before the program it runs, so the whole group is waited for.
func EndGroup(pid int, kill <-chan time.Time) {
	// A failed signal means the group is gone, which is what is wanted.
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	look := time.NewTicker(groupPoll)
	defer look.Stop()
	for GroupRuns(pid) {
		select {
		case <-kill:
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			return
		case <-look.C:
		}
	}
}

// GroupRuns says whether a process group still has a process, also one of another user.
func GroupRuns(pid int) bool {
	err := syscall.Kill(-pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// exitCode is the exit code as a shell shows it: 128 and the signal for one a signal ended.
func exitCode(st *os.ProcessState) int {
	if ws, ok := st.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return st.ExitCode()
}

// tail is the end of a stream, and how many lines before it were dropped.
type tail struct {
	data    []byte
	dropped int
}

// readTail reads r to its end, or to its deadline, and keeps the last shellOutputMax bytes.
func readTail(r io.Reader) tail {
	var t tail
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		t.data = append(t.data, buf[:n]...)
		if over := len(t.data) - shellOutputMax; over > 0 {
			t.dropped += bytes.Count(t.data[:over], []byte("\n"))
			t.data = append(t.data[:0], t.data[over:]...)
		}
		if err != nil {
			return t
		}
	}
}
