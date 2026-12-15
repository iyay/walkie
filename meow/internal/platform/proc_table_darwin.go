//go:build darwin

package platform

import (
	"bytes"
	"encoding/binary"
	"strings"

	"golang.org/x/sys/unix"
)

func readProcTableOS() (map[int]procEntry, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	table := make(map[int]procEntry, len(procs))
	for i := range procs {
		p := &procs[i]
		pid := int(p.Proc.P_pid)
		args := processArgs(pid)
		if args == "" {
			// A process of another user hides its arguments. Its short name still tells
			// what it is.
			args = cString(p.Proc.P_comm[:])
		}
		table[pid] = procEntry{
			PID:   pid,
			PPID:  int(p.Eproc.Ppid),
			Start: int64(p.Proc.P_starttime.Sec),
			Args:  args,
		}
	}
	return table, nil
}

// processArgs reads a process's argv from KERN_PROCARGS2: a count, the program path, some
// zero bytes, then argc words split by zero bytes. Empty when the kernel refuses.
func processArgs(pid int) string {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(raw) < 4 {
		return ""
	}
	argc := int(binary.LittleEndian.Uint32(raw[:4]))
	rest := raw[4:]
	// Skip the program path, then the zero bytes after it.
	if i := bytes.IndexByte(rest, 0); i >= 0 {
		rest = bytes.TrimLeft(rest[i:], "\x00")
	} else {
		return ""
	}
	words := make([]string, 0, min(argc, len(rest)))
	for len(words) < argc && len(rest) > 0 {
		i := bytes.IndexByte(rest, 0)
		if i < 0 {
			i = len(rest)
		}
		words = append(words, string(rest[:i]))
		if i == len(rest) {
			break
		}
		rest = rest[i+1:]
	}
	return strings.Join(words, " ")
}

func cString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

// BootTime is when the machine booted, in Unix seconds, from kern.boottime.
func BootTime() (int64, error) {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return 0, err
	}
	return tv.Sec, nil
}
