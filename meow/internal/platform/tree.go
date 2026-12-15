package platform

import (
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ProcessTree reads a process and ends one. A test replaces both, so a test never signals
// anything. Start is optional: when it is set and knows a process, the owner walk takes the
// start time from it and forks nothing more.
type ProcessTree struct {
	Look  func(pid int) (ppid int, command string, ok bool)
	Kill  func(pid int) error
	Start func(pid int) (unix int64, ok bool)
}

// NewProcessTree reads process parents from the shared process table and ends a process with
// SIGTERM. Only a platform with no table reader falls back to one ps per process.
func NewProcessTree() ProcessTree {
	return ProcessTree{
		Look: func(pid int) (int, string, bool) {
			if e, ok, err := sharedProcEntry(pid); err == nil {
				return e.PPID, e.Args, ok
			}
			return psLook(pid)
		},
		Start: func(pid int) (int64, bool) {
			e, ok, err := sharedProcEntry(pid)
			return e.Start, ok && err == nil && e.Start != 0
		},
		Kill: func(pid int) error { return exec.Command("kill", "-TERM", strconv.Itoa(pid)).Run() },
	}
}

// psLook reads one process's parent and command line with ps.
func psLook(pid int) (int, string, bool) {
	out, err := exec.Command("ps", "-o", "ppid=,args=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, "", false
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return 0, "", false
	}
	ppid, err := strconv.Atoi(fields[0])
	if err != nil {
		return 0, "", false
	}
	return ppid, strings.Join(fields[1:], " "), true
}

// ProgramOf is the program name in a command line. omp and pi run under bun or node, so for
// those the script path names the program instead. The installed OpenCode V2 executable is
// opencode.exe, the exact name ownership.HarnessResume knows as opencode. A Claude Code
// conversation can run as one of Claude's versioned files, and that is still claude.
func ProgramOf(command string) string {
	words := strings.Fields(command)
	if len(words) == 0 {
		return ""
	}
	if ClaudeVersionFile(words[0]) {
		return "claude"
	}
	name := filepath.Base(words[0])
	if (name == "bun" || name == "node") && len(words) > 1 {
		name = filepath.Base(words[1])
	}
	if name == "opencode.exe" {
		return "opencode"
	}
	return name
}

// claudeVersion is how Claude Code names each version it keeps, like 2.1.345.
var claudeVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

// ClaudeVersionFile says whether a path is a file named like a version in a folder versions
// inside a folder claude, like <data>/claude/versions/2.1.345. Only the path as written
// counts, so a look-alike in any other folder stays what it is.
func ClaudeVersionFile(path string) bool {
	dir := filepath.Dir(path)
	return claudeVersion.MatchString(filepath.Base(path)) && filepath.Base(dir) == "versions" && filepath.Base(filepath.Dir(dir)) == "claude"
}

// LookProgram finds a program on PATH. A seam, so a test can say which programs are there.
var LookProgram = exec.LookPath

// LeaseNow is the clock a watch lease is written and judged by. It is a variable so a test
// can set the time, and no test waits ten seconds for a lease to age.
var LeaseNow = time.Now

// ProcessStartIdentity is when a process started, as text, so a reused pid can be told from
// the original process. Empty and false when the process is gone or the platform says nothing.
func ProcessStartIdentity(pid int) (string, bool) {
	if pid <= 0 {
		return "", false
	}
	// ps prints the start time on macOS and Linux alike, and needs no platform file.
	out, err := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return "", false
	}
	start := strings.TrimSpace(string(out))
	if start == "" {
		return "", false
	}
	return start, true
}
