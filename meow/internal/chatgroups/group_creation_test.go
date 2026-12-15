package chatgroups

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"walkie/internal/delivery"
	"walkie/internal/launcher"
	"walkie/internal/ownership"
	"walkie/internal/terminals"
)

// stateWriter is one state file writer. save writes the file in dir for one side, and file says
// where that is.
type stateWriter struct {
	name string
	file func(dir string) string
	save func(dir, side string) error
}

func stateWriters() []stateWriter {
	// Long values, so half of a file is easy to tell from a whole one.
	big := func(side string) string { return strings.Repeat(side, 4096) }
	return []stateWriter{
		{"ownership.WriteBinding",
			func(dir string) string { return filepath.Join(dir, "owner") },
			func(dir, side string) error {
				return ownership.WriteBinding(filepath.Join(dir, "owner"), big(side)+"\n")
			}},
		{"SaveLoginPath",
			func(dir string) string { return launcher.LoginPath(dir) },
			func(dir, side string) error { return SaveLoginPath(dir, big(side)) }},
		{"terminals.SaveRexServer",
			func(dir string) string { return terminals.RexServerPath(dir) },
			func(dir, side string) error {
				return terminals.SaveRexServer(dir, terminals.RexServer{Socket: big(side), Program: side})
			}},
		{"CreationStore.Save",
			func(dir string) string { return NewCreationStore(dir, "acct").File },
			func(dir, side string) error {
				return NewCreationStore(dir, "acct").Save(GroupCreationGuard{Name: big(side), Phase: side})
			}},
		{"delivery.Store.Save",
			func(dir string) string { return delivery.NewStore(dir).Path(1, "item") },
			func(dir, side string) error {
				return delivery.NewStore(dir).Save(delivery.Record{Session: 1, Source: "item", Text: big(side)})
			}},
		{"SavePendingGroup",
			func(dir string) string { p, _ := PendingGroupPath(dir, "123@g.us"); return p },
			func(dir, side string) error {
				return SavePendingGroup(dir, PendingGroup{Group: "123@g.us", Workspace: big(side)})
			}},
	}
}

// Two processes can save the same state file at the same moment. Each save must finish with
// no error, and the file must end up as one side's whole content, in the same folder, with
// no temp file left behind and the mode kept at 0600.
func TestStateWritersRaceSafely(t *testing.T) {
	for _, w := range stateWriters() {
		t.Run(w.name, func(t *testing.T) {
			// What each side writes alone is what a whole file looks like.
			whole := map[string]string{}
			for _, side := range []string{"a", "b"} {
				solo := t.TempDir()
				if err := w.save(solo, side); err != nil {
					t.Fatalf("solo save %s: %v", side, err)
				}
				data, err := os.ReadFile(w.file(solo))
				if err != nil {
					t.Fatal(err)
				}
				whole[side] = string(data)
			}

			dir := t.TempDir()
			start := make(chan struct{})
			errs := make(chan error, 400)
			var wg sync.WaitGroup
			for _, side := range []string{"a", "b"} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					for i := 0; i < 200; i++ {
						if err := w.save(dir, side); err != nil {
							errs <- fmt.Errorf("side %s save %d: %w", side, i, err)
							return
						}
					}
				}()
			}
			close(start)
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Errorf("%v", err)
			}

			data, err := os.ReadFile(w.file(dir))
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != whole["a"] && string(data) != whole["b"] {
				t.Errorf("file is neither side's whole content (%d bytes)", len(data))
			}
			info, err := os.Stat(w.file(dir))
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0600 {
				t.Errorf("mode %v, want 0600", info.Mode().Perm())
			}
			left, _ := os.ReadDir(filepath.Dir(w.file(dir)))
			for _, e := range left {
				if e.Name() != filepath.Base(w.file(dir)) && strings.Contains(e.Name(), ".tmp") {
					t.Errorf("temp file left behind: %s", e.Name())
				}
			}
		})
	}
}
