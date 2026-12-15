//go:build linux

package platform

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// clockTicksPerSecond is what /proc counts start times in. Linux keeps it at 100 on every
// platform walkie runs on.
const clockTicksPerSecond = 100

func readProcTableOS() (map[int]procEntry, error) {
	boot, err := BootTime()
	if err != nil {
		return nil, err
	}
	dirs, err := filepath.Glob("/proc/[0-9]*")
	if err != nil {
		return nil, err
	}
	table := make(map[int]procEntry, len(dirs))
	for _, dir := range dirs {
		pid, err := strconv.Atoi(filepath.Base(dir))
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join(dir, "stat"))
		if err != nil {
			// The process ended while the table was read.
			continue
		}
		ppid, ticks, comm, ok := parseProcStat(string(stat))
		if !ok {
			continue
		}
		args := ""
		if raw, err := os.ReadFile(filepath.Join(dir, "cmdline")); err == nil {
			args = strings.Join(strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00"), " ")
		}
		if args == "" {
			// A kernel thread has no command line; ps shows its name in brackets.
			args = "[" + comm + "]"
		}
		table[pid] = procEntry{PID: pid, PPID: ppid, Start: boot + ticks/clockTicksPerSecond, Args: args}
	}
	return table, nil
}

// parseProcStat reads the parent and the start time (in ticks since boot) from a stat line.
// The name sits in brackets and may hold spaces and brackets, so the fields after it are
// found from the last closing bracket.
func parseProcStat(line string) (ppid int, startTicks int64, comm string, ok bool) {
	open, end := strings.IndexByte(line, '('), strings.LastIndexByte(line, ')')
	if open < 0 || end < open {
		return 0, 0, "", false
	}
	fields := strings.Fields(line[end+1:])
	// fields[0] is the state (field 3), so the parent (4) is fields[1] and the start time
	// (22) is fields[19].
	if len(fields) < 20 {
		return 0, 0, "", false
	}
	ppid, err1 := strconv.Atoi(fields[1])
	startTicks, err2 := strconv.ParseInt(fields[19], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, 0, "", false
	}
	return ppid, startTicks, line[open+1 : end], true
}

// BootTime is when the machine booted, in Unix seconds, from the btime line of /proc/stat.
func BootTime() (int64, error) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, err
	}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if rest, ok := bytes.CutPrefix(line, []byte("btime ")); ok {
			return strconv.ParseInt(strings.TrimSpace(string(rest)), 10, 64)
		}
	}
	return 0, errNoProcTable
}
