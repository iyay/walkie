package harnessrt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

var ErrCodexResetObsolete = errors.New("obsolete Codex reset recovery")

type codexReset struct {
	Attempt   string
	Target    CodexStatusTarget
	Dev, Ino  uint64
	Started   bool
	Candidate string
	Done      bool
}

func ResetPath(d string) string { return filepath.Join(d, "codex-reset.json") }

func ReadCodexReset(d string) (codexReset, error) {
	var r codexReset
	b, err := os.ReadFile(ResetPath(d))
	if err != nil {
		return r, err
	}
	if len(b) > 16*1024 {
		return r, errors.New("Codex reset record is too large")
	}
	if err = json.Unmarshal(b, &r); err != nil {
		return r, err
	}
	if r.Attempt == "" || r.Target.N < 1 || r.Target.Binding.Thread == "" {
		return r, errors.New("invalid Codex reset record")
	}
	r.Target.Folder = clienv.FolderID{Dev: r.Dev, Ino: r.Ino}
	return r, nil
}

func CodexResetPending(d string) bool {
	r, err := ReadCodexReset(d)
	return !os.IsNotExist(err) && (err != nil || !r.Done)
}

func SaveCodexReset(r codexReset) error {
	r.Dev, r.Ino = r.Target.Folder.Dev, r.Target.Folder.Ino
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return statedir.WriteFileSynced(ResetPath((&clienv.Env{Dir: r.Target.Dir}).SessionDir(r.Target.N)), append(b, '\n'))
}

func ResetRecord(target CodexStatusTarget, recover bool) (codexReset, bool, error) {
	d := (&clienv.Env{Dir: target.Dir}).SessionDir(target.N)
	r, err := ReadCodexReset(d)
	pending := !os.IsNotExist(err) && (err != nil || !r.Done)
	if pending {
		if err != nil {
			return r, pending, fmt.Errorf("cannot read pending reset: %w", err)
		}
		if !recover {
			return r, pending, ErrCodexResetPending
		}
		// A failed watcher start may have already committed the proven binding.
		expected := r.Target
		if r.Candidate != "" && target.Binding.Thread == r.Candidate {
			expected.Binding.Thread = r.Candidate
		}
		if target != expected {
			return r, pending, errors.New("pending reset belongs to another owner or session")
		}
		r.Target = target
	} else {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return r, pending, err
		}
		r = codexReset{Attempt: hex.EncodeToString(nonce[:]), Target: target}
		if err = SaveCodexReset(r); err != nil {
			return r, pending, err
		}
	}

	return r, pending, nil
}

func ResetCodex(c *clienv.Env, ctx context.Context, n int, recover bool, run terminals.TermRun, ready func(context.Context, int) error) error {
	return ResetCodexAttempt(c, ctx, n, recover, run, ready, "")
}

func ResetCodexAttempt(c *clienv.Env, ctx context.Context, n int, recover bool, run terminals.TermRun, ready func(context.Context, int) error, attempt string) error {
	ctx, cancel := context.WithTimeout(ctx, clienv.NewSessionWait)
	defer cancel()
	d := c.SessionDir(n)
	unlock, err := CodexHandoffLock(d, true)
	if err != nil {
		return err
	}
	defer unlock()
	if attempt != "" {
		current, err := ReadCodexReset(d)
		if err != nil || current.Attempt != attempt || current.Done {
			return ErrCodexResetObsolete
		}
	}
	target, err := CodexStatusTargetFor(c, ctx, n, run)
	if err != nil {
		return err
	}
	r, pending, err := ResetRecord(target, recover)
	if err != nil {
		return err
	}
	// A resume requested by an agent must let that turn finish before touching the prompt.
	if recover {
		for {
			if err = target.owned(ctx, run); err != nil {
				return err
			}
			vt, err := terminals.PaneCapture(ctx, run, target.Pane)
			if err != nil {
				return err
			}
			if CodexStatusIdle(vt) {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(clienv.NewSessionPoll):
			}
		}
	}
	// Persisted suspension comes before even the baseline query.
	id, err := target.Query(ctx, run)
	if err != nil {
		return err
	}
	if !recover {
		if id != target.Binding.Thread {
			return errors.New("native status disagrees with the saved binding; run walkie resume in the owning Codex pane")
		}
		// Record intent before either typing call: a restart must never issue /new twice.
		r.Started = true
		if err = SaveCodexReset(r); err != nil {
			return err
		}
		guarded := func(ctx context.Context, argv []string, dir string) (string, error) {
			if err := target.owned(ctx, run); err != nil {
				return "", err
			}
			return run(ctx, argv, dir)
		}
		vt, err := terminals.PaneCapture(ctx, run, target.Pane)
		if err != nil {
			return err
		}
		if !CodexStatusIdle(vt) {
			return errors.New("Codex is no longer idle")
		}
		if err = terminals.TypeInto(ctx, guarded, target.Pane, "/new"); err != nil {
			return err
		}
		// The query waits for the empty prompt; no further reset command is ever sent.
		for {
			if err = target.owned(ctx, run); err != nil {
				return err
			}
			vt, err = terminals.PaneCapture(ctx, run, target.Pane)
			if err != nil {
				return err
			}
			if CodexStatusIdle(vt) {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(clienv.NewSessionPoll):
			}
		}
		id, err = target.Query(ctx, run)
		if err != nil {
			return err
		}
		if id == target.Binding.Thread {
			return errors.New("Codex still reports the old thread; reset remains suspended")
		}
	}
	if pending && r.Started && r.Candidate == "" && id == r.Target.Binding.Thread {
		return errors.New("native status still names the uncertain old thread; reset remains suspended")
	}
	if r.Candidate != "" && id != r.Candidate {
		return errors.New("native status disagrees with the reset destination")
	}
	r.Candidate = id
	if err = SaveCodexReset(r); err != nil {
		return err
	}
	if err = target.owned(ctx, run); err != nil {
		return err
	}
	if !clienv.StopWatcherWithReason(c, n, fmt.Sprintf("WATCHER STOPPED: Codex reset moved session #%d", n)) || clienv.WatchedByOther(c, n) {
		return errors.New("old watcher did not stop")
	}
	if err = target.owned(ctx, run); err != nil {
		return err
	}
	if id != target.Binding.Thread {
		if err = writeSessionBinding(c, n, SessionOwner{ID: target.Binding.Thread, Evidence: target.Binding.Home}, SessionOwner{ID: id, Evidence: target.Binding.Home}); err != nil {
			return err
		}
	}
	// Keep the proven process and pane; a daemon is not the new Codex owner.
	target.Binding.Thread = id
	r.Target = target
	if err = SaveCodexReset(r); err != nil {
		return err
	}
	for _, mark := range []string{"stop", "idle"} {
		if err = os.Remove(filepath.Join(d, mark)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	clienv.TouchSeen(d)
	if err = ready(ctx, n); err != nil {
		return err
	}
	if err = target.owned(ctx, run); err != nil {
		return err
	}
	current, err := ReadCodexReset(d)
	if err != nil || current.Attempt != r.Attempt {
		return errors.New("reset attempt changed before completion")
	}
	r.Done = true
	return SaveCodexReset(r)
}
