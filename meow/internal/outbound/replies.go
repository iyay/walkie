package outbound

import (
	"encoding/json"
	"fmt"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
)

// Replies shows and resolves the attempts of one session. A reply stays visible until a
// person says what happened to it, so no reply is dropped or retried blindly.
func Replies(c *clienv.Env, args []string) int {
	usage := func() int {
		fmt.Fprint(c.Err, "usage: walkie replies <n> [show|accepted|retry <queue item id>] | <n> accepted --all\n")
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	n, ok := statedir.ParseSession(args[0])
	if !ok {
		return usage()
	}
	store := delivery.NewStore(c.Dir)
	if len(args) == 1 {
		recs, err := store.List(n)
		if err != nil {
			fmt.Fprintf(c.Err, "walkie replies: %v\n", err)
			return 1
		}
		if len(recs) == 0 {
			fmt.Fprintf(c.Out, "session #%d: no handoff attempts\n", n)
			return 0
		}
		for _, rec := range recs {
			if rec.Unreadable {
				fmt.Fprintf(c.Out, "%s · unreadable · its file cannot be read; check it by hand\n", rec.Source)
				continue
			}
			fmt.Fprintf(c.Out, "%s · %s · attempts %d · to %s · %s\n", rec.Source, rec.State, rec.Attempts, rec.Harness, OneLine(rec.Text))
		}
		return 0
	}
	if len(args) != 3 {
		return usage()
	}
	action, source := args[1], args[2]
	if action == "accepted" && source == "--all" {
		return acceptAll(c, store, n)
	}
	// A reply that was moved to another session is settled on its reroute record, so a retry
	// goes back to the user's choice instead of to the session that stopped.
	if action == "accepted" || action == "retry" {
		if handled, code := rerouteRecover(c, n, source, action); handled {
			return code
		}
	}
	switch action {
	case "show":
		rec, err := store.Load(n, source)
		if err != nil {
			fmt.Fprintf(c.Err, "walkie replies: %v\n", err)
			return 1
		}
		data, _ := json.MarshalIndent(rec, "", "  ")
		fmt.Fprintf(c.Out, "%s\n", data)
		return 0
	case "accepted":
		if err := store.Mark(n, source, delivery.AdmissionConfirmed, "accepted by hand"); err != nil {
			fmt.Fprintf(c.Err, "walkie replies: %v\n", err)
			return 1
		}
		fmt.Fprintf(c.Out, "session #%d: %s accepted\n", n, source)
		return 0
	case "retry":
		rec, err := store.Load(n, source)
		if err != nil {
			fmt.Fprintf(c.Err, "walkie replies: %v\n", err)
			return 1
		}
		rec.Attempts++
		rec.Refusals = 0
		rec.State = delivery.AdmissionQueued
		rec.Updated = time.Now()
		rec.History = append(rec.History, time.Now().Format(time.RFC3339)+" queued: retried by hand")
		if err := store.Save(rec); err != nil {
			fmt.Fprintf(c.Err, "walkie replies: %v\n", err)
			return 1
		}
		// A retry of an attempt that may have landed can deliver it twice; the user decides.
		fmt.Fprintf(c.Out, "session #%d: %s queued again; retrying may deliver a duplicate\n", n, source)
		return 0
	}
	return usage()
}

// acceptAll confirms every reply of session n that only waits for the agent to say it read
// it. A parked, refused, inflight or unreadable reply needs a person to look, so it is left.
func acceptAll(c *clienv.Env, store *delivery.Store, n int) int {
	recs, err := store.List(n)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie replies: %v\n", err)
		return 1
	}
	accepted := 0
	for _, rec := range recs {
		if rec.Unreadable || rec.State != delivery.AdmissionUncertain || rec.Parked {
			continue
		}
		if err := store.Mark(n, rec.Source, delivery.AdmissionConfirmed, "accepted by hand"); err != nil {
			fmt.Fprintf(c.Err, "walkie replies: %v\n", err)
			return 1
		}
		fmt.Fprintf(c.Out, "session #%d: %s accepted\n", n, rec.Source)
		accepted++
	}
	if accepted == 0 {
		fmt.Fprintf(c.Out, "session #%d: no uncertain reply to accept\n", n)
	}
	return 0
}
