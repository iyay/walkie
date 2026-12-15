package platform

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Lifecycle makes sure one daemon serves one state folder. A start is the only moment a
// second daemon could appear, so every start holds the state folder's lifecycle lock first.
type Lifecycle struct {
	dir    string
	socket string
	lock   string
	// Alive says whether a daemon answers on the socket. A test replaces it.
	Alive func(context.Context) bool
	// Start launches the daemon. nil means this executable, in the background.
	Start func(context.Context) error
	// Ready is how long a started daemon gets to answer.
	Ready time.Duration
}

// SpawnDaemon starts a daemon for one state folder. A variable, so a CLI test can prove a
// failed start without running another copy of the test binary.
var SpawnDaemon = startSelfDaemon

// NewLifecycle is the real thing: a socket probe and this executable as the daemon.
func NewLifecycle(dir string) *Lifecycle {
	l := &Lifecycle{
		dir:    dir,
		socket: filepath.Join(dir, "meow.sock"),
		lock:   filepath.Join(dir, "lifecycle.lock"),
		Ready:  20 * time.Second,
	}
	l.Alive = func(ctx context.Context) bool { return ProbeDaemon(ctx, l.socket) }
	l.Start = func(context.Context) error { return SpawnDaemon(dir) }
	return l
}

// ErrMeowOff says the daemon is off on purpose, turned off by the user or by itself after
// WhatsApp refused its link; a start must not undo that.
var ErrMeowOff = errors.New("walkie daemon is off (walkie daemon off); run walkie daemon on to use it")

// Ensure leaves one daemon running. Callers inside the lock see the daemon the first caller
// started, so concurrent starts end with one daemon and one WhatsApp connection.
func (l *Lifecycle) Ensure(ctx context.Context) error {
	if err := SocketPathError(runtime.GOOS, l.dir); err != nil {
		return err
	}
	if st, off := ReadOffMark(l.dir); off {
		// The kill switch: setup and sends never bring the daemon back on their own. When the
		// daemon set it, the error says why, so every caller that prints it names the reason.
		return st.Err(time.Now())
	}
	if err := os.MkdirAll(l.dir, 0700); err != nil {
		return fmt.Errorf("cannot make the state folder: %w", err)
	}
	unlock, err := l.LockFile(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if l.Alive(ctx) {
		return nil
	}
	// A socket file is left alone even when nothing answers: a daemon the login agent started
	// may have just made it, and listen clears a stale one under the daemon lock.
	if err := l.Start(ctx); err != nil {
		return err
	}
	deadline := time.Now().Add(l.Ready)
	for {
		if l.Alive(ctx) {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("walkie daemon did not start; see %s", filepath.Join(l.dir, "daemon.log"))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// LockFile takes the state folder's lifecycle lock, waiting for another start to finish, and
// gives the unlock back. The wait ends with ctx, so no command hangs on a stuck start.
func (l *Lifecycle) LockFile(ctx context.Context) (func(), error) {
	f, err := os.OpenFile(l.lock, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("cannot open the lifecycle lock: %w", err)
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			f.Close()
			return nil, fmt.Errorf("cannot take the lifecycle lock: %w", err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// startSelfDaemon starts this executable as the daemon, in its own session so it outlives
// the command that started it, with its output in state/daemon.log for a failed start to
// explain.
func startSelfDaemon(dir string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("cannot find the walkie executable: %w", err)
	}
	log, err := os.OpenFile(filepath.Join(dir, "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("cannot write the daemon log: %w", err)
	}
	cmd := exec.Command(exe, "daemon", dir)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		log.Close()
		return fmt.Errorf("cannot start the daemon: %w", err)
	}
	log.Close()
	// The child outlives this command; its exit is waited for so it leaves no zombie behind.
	go func() { cmd.Wait() }()
	return nil
}

// ProbeDaemon says whether a daemon answers on this socket. A dial that connects means it is
// there: the daemon runs one request at a time, so one busy with a long send answers late,
// and a late answer is not proof that it is gone. A socket file with nothing behind it, a
// daemon that died, refuses the dial.
func ProbeDaemon(ctx context.Context, socket string) bool {
	if ctx.Err() != nil {
		return false
	}
	// A cancelled start gives up at once instead of waiting out the dial.
	dialer := net.Dialer{Timeout: time.Second}
	if deadline, ok := ctx.Deadline(); ok {
		dialer.Deadline = deadline
	}
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// ErrAnotherDaemon says a second daemon was refused because one already serves the folder.
var ErrAnotherDaemon = errors.New("another walkie daemon already serves")

// DaemonLock takes the state folder's daemon lock without waiting, and gives the release
// back. A second daemon exits at once instead of opening a second WhatsApp connection over
// the same store, whether the first one came from the CLI or from an old launchd plist.
func DaemonLock(dir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("cannot open the daemon lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		// Only a lock someone else holds means a second daemon; a file system without locks
		// must say so, or the user hunts a daemon that does not exist.
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("%w %s", ErrAnotherDaemon, dir)
		}
		return nil, fmt.Errorf("cannot take the daemon lock: %w", err)
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// HoldStoppedDaemon takes the daemon lock of dir and keeps it until release, for a command that
// needs the daemon stopped for its whole run. Holding it proves no daemon runs, and a daemon that
// starts meanwhile exits at once. Any error, a lock someone holds or one that cannot be read,
// means the daemon may run. A folder that does not exist has no daemon.
func HoldStoppedDaemon(dir string) (func(), error) {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return func() {}, nil
	}
	return DaemonLock(dir)
}

// PIDKiller stops the process a pid file names, but only while its command line still says
// what the file claims. A pid is reused by any program after the old one ends, so a stale
// pid file never authorizes killing an unrelated process.
type PIDKiller struct {
	Command func(pid int) string // the full command line, empty when the process is gone
	Kill    func(pid int) error
}

// NewPIDKiller reads command lines with ps and ends a process with SIGTERM.
func NewPIDKiller() PIDKiller {
	return PIDKiller{
		Command: func(pid int) string {
			out, err := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(out))
		},
		Kill: func(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) },
	}
}

// ProcessCommand is the command line of a pid, empty when the process is gone. A variable, so
// a test can describe a watcher without running one.
var ProcessCommand = NewPIDKiller().Command

// PIDKillerFor builds the killer a stop uses. A test replaces it, so a test never signals a
// process of the machine it runs on.
var PIDKillerFor = NewPIDKiller

// Stop ends the process in pidFile when its command line contains marker, and removes the pid
// file with it. It reports whether a process was stopped.
func (k PIDKiller) Stop(pidFile string, matches func(command string) bool) bool {
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return false
	}
	cmd := k.Command(pid)
	if cmd == "" || !matches(cmd) {
		return false
	}
	if k.Kill(pid) != nil {
		return false
	}
	os.Remove(pidFile)
	return true
}

// socketPathLimit is the longest socket path the system takes. macOS keeps 104 bytes for it
// and Linux 108, and the last byte of each is the end mark.
func socketPathLimit(goos string) int {
	if goos == "darwin" {
		return 103
	}
	return 107
}

// SocketPathError says why the daemon could not bind <dir>/meow.sock, or nil when it can.
// The system fails that bind with only "invalid argument", and the daemon would already have
// asked WhatsApp for a pairing code by then, so every start checks the length first.
func SocketPathError(goos, dir string) error {
	socket := filepath.Join(dir, "meow.sock")
	if limit := socketPathLimit(goos); len(socket) > limit {
		return fmt.Errorf("the walkie state folder path is too long: %s is %d bytes and the socket path may be at most %d; set WALKIE_STATE to a shorter folder", socket, len(socket), limit)
	}
	return nil
}
