package harnesskit

import (
	"context"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// LeaseState is what omp says about a session's lease. omp holds the lease while a process
// writes to the session, and the kernel drops it when that process dies.
type LeaseState int

const (
	// LeaseUnknown comes first so a state nobody set never reads as free.
	LeaseUnknown LeaseState = iota
	LeaseHeld
	LeaseFree
)

// ompLeaseTimeout bounds the check. omp starts slowly, and a resume must not hang on it.
const ompLeaseTimeout = 10 * time.Second

// OmpLeaseOutput runs omp's own check. It looks at the lease without taking it, so it can never
// make a running omp lose its session. A test replaces it.
var OmpLeaseOutput = func(id string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ompLeaseTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "omp", "session", "lease", "--json", "--", id)
	// A wrapper's child can keep stdout open after the kill, so stop waiting for it soon after.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	return string(out), err
}

// OmpLease asks omp about one session. Only a clean answer gives held or free. Everything else
// is unknown, so an older omp with no such command never moves a session.
func OmpLease(id string) LeaseState {
	if id == "" {
		return LeaseUnknown
	}
	out, err := OmpLeaseOutput(id)
	if err != nil {
		return LeaseUnknown
	}
	// A wrapper around omp can print its own lines, so the last JSON line is the answer.
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		var answer struct {
			Held    *[]string `json:"held"`
			Unknown *[]string `json:"unknown"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(lines[i])), &answer) != nil {
			continue
		}
		if answer.Held == nil || answer.Unknown == nil {
			return LeaseUnknown
		}
		switch {
		case slices.Contains(*answer.Unknown, id):
			return LeaseUnknown
		case slices.Contains(*answer.Held, id):
			return LeaseHeld
		}
		return LeaseFree
	}
	return LeaseUnknown
}
