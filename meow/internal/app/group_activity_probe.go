package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/types"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

func openGroupActivityProbe(s *server, setting string, report func(string)) (*chatgroups.GroupActivityProbe, error) {
	if setting == "" {
		return nil, nil
	}
	if setting != "4" {
		return nil, errors.New("activity probe requires session 4")
	}
	d := newCLI(s.dir).SessionDir(4)
	group := strings.TrimSpace(statedir.SessionFile(d, "group"))
	jid, err := types.ParseJID(group)
	if err != nil || jid.Server != types.GroupServer || jid.User == "" {
		return nil, errors.New("activity probe target is missing or invalid")
	}
	groups, _, err := clienv.GroupsIn(s.dir)
	if err != nil || !groups[group] {
		return nil, errors.New("activity probe target is not owned")
	}
	f, err := os.OpenFile(filepath.Join(d, "activity-probe.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, errors.New("activity probe cannot create private log")
	}
	self, lid := s.wa.Self()
	selfJID, _ := types.ParseJID(self)
	lidJID, _ := types.ParseJID(lid)
	return startGroupActivityProbe(jid, selfJID, lidJID, f, time.Now, 10*time.Minute, report), nil
}

func startGroupActivityProbe(group, self, lid types.JID, w io.WriteCloser, now func() time.Time, lifetime time.Duration, report func(string)) *chatgroups.GroupActivityProbe {
	p := &chatgroups.GroupActivityProbe{Group: group.ToNonAD(), Self: self.ToNonAD(), Lid: lid.ToNonAD(), Now: now, Deadline: now().Add(lifetime), Queue: make(chan chatgroups.ActivityRecord, 64), Stop: make(chan struct{}), Done: make(chan struct{})}
	go func() {
		var written uint64
		defer close(p.Done)
		defer func() {
			p.Once.Do(func() { close(p.Stop) })
			// An event already entering the queue must count before the final report.
			for p.Observing.Load() != 0 {
				runtime.Gosched()
			}
			if err := w.Close(); err != nil {
				report("activity probe log close failed")
			}
			report(fmt.Sprintf("activity probe stopped; dropped %d records", p.Accepted.Load()-written))
		}()
		timer := time.NewTimer(lifetime)
		defer timer.Stop()
		size := 0
		write := func(r chatgroups.ActivityRecord) bool {
			if !p.Now().Before(p.Deadline) {
				report("activity probe expired")
				return false
			}
			data, _ := json.Marshal(r)
			data = append(data, '\n')
			if size+len(data) > 256*1024 {
				report("activity probe log reached byte cap")
				return false
			}
			n, err := w.Write(data)
			if err != nil || n != len(data) {
				report("activity probe log write failed")
				return false
			}
			size += n
			written++
			return true
		}
		for {
			select {
			case <-timer.C:
				report("activity probe expired")
				return
			case r := <-p.Queue:
				if !write(r) {
					return
				}
			case <-p.Stop:
				for {
					select {
					case r := <-p.Queue:
						if !write(r) {
							return
						}
					default:
						return
					}
				}
			}
		}
	}()
	return p
}
