package watching

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
)

// WatchCaller is the harness process that runs this watch, found the way a start records it.
// It is read from the process table, not from the session's record: a harness that came back
// in a new process runs walkie watch before anything rewrites that record. A test replaces it.
var WatchCaller = func(c *clienv.Env, n int) (ownership.Record, bool) {
	harness := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "harness"))
	if len(ownership.HarnessPrograms[harness]) == 0 {
		harness = "Agent"
	}
	rec, err := ownership.Find(harness)
	return rec, err == nil && rec.Pid > 0
}

// LastBatchFile holds the replies the last printing run handed to the agent, and the harness
// process that ran it.
const LastBatchFile = "last-batch"

type lastBatch struct {
	IDs     []string         `json:"ids"`
	Harness ownership.Record `json:"harness"`
	// HarnessID is the conversation the session was bound to. A /clear or /new keeps the
	// process but starts a conversation that never saw the batch.
	HarnessID string `json:"harness_id"`
}

// SaveLastBatch keeps the replies a printing run just showed the agent, so the next watch can
// take them as read and the agent only has to start it again. Without a known harness process
// nothing is kept: the next watch could not tell the same agent from a new one. It says whether
// the list was kept.
func SaveLastBatch(c *clienv.Env, n int, ids []string) bool {
	d := c.SessionDir(n)
	if len(ids) == 0 {
		DropLastBatch(d)
		return false
	}
	owner, ok := WatchCaller(c, n)
	if !ok {
		DropLastBatch(d)
		return false
	}
	data, _ := json.Marshal(lastBatch{IDs: ids, Harness: owner, HarnessID: strings.TrimSpace(statedir.SessionFile(d, "harness-id"))})
	if err := statedir.WriteFile(filepath.Join(d, LastBatchFile), string(data)+"\n"); err != nil {
		fmt.Fprintf(c.Err, "session #%d: cannot keep the last batch, its replies stay uncertain: %v\n", n, err)
		return false
	}
	return true
}

// DropLastBatch forgets the last batch, so its replies stay uncertain.
func DropLastBatch(d string) {
	if err := os.Remove(filepath.Join(d, LastBatchFile)); err != nil && !os.IsNotExist(err) {
		fmt.Fprintln(os.Stderr, "walkie: last batch:", err)
	}
}

// AcceptLastBatch confirms the replies the last printing run showed, once the agent starts
// the watcher again from the same harness process and conversation. A harness that died and
// came back is a new process, and a /clear is a new conversation: either may never have read
// them, so they stay uncertain. Only a reply that is still
// uncertain and not set aside is confirmed; the list goes either way.
func AcceptLastBatch(c *clienv.Env, n int) {
	d := c.SessionDir(n)
	var batch lastBatch
	if json.Unmarshal([]byte(statedir.SessionFile(d, LastBatchFile)), &batch) != nil {
		DropLastBatch(d)
		return
	}
	defer DropLastBatch(d)
	// Only the same process, still in the same conversation, read the batch.
	if owner, ok := WatchCaller(c, n); !ok || owner != batch.Harness || strings.TrimSpace(statedir.SessionFile(d, "harness-id")) != batch.HarnessID {
		return
	}
	store := delivery.NewStore(c.Dir)
	var accepted []string
	for _, id := range batch.IDs {
		rec, err := store.Load(n, id)
		if err != nil || rec.State != delivery.AdmissionUncertain || rec.Parked {
			continue
		}
		if err := store.Mark(n, id, delivery.AdmissionConfirmed, "accepted by the next watch"); err != nil {
			fmt.Fprintf(c.Err, "session #%d: %s stays uncertain: %v\n", n, id, err)
			continue
		}
		accepted = append(accepted, id)
	}
	if len(accepted) > 0 {
		fmt.Fprintf(c.Out, "accepted from the last batch: %s\n", strings.Join(accepted, ", "))
	}
}
