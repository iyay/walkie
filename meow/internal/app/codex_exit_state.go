package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/whatsapp"
)

type codexExitOperation struct {
	ID       string                    `json:"id"`
	Target   harnessrt.CodexExitTarget `json:"target"`
	Deadline time.Time                 `json:"deadline"`
	Stage    string                    `json:"stage"`
	Result   string                    `json:"result"`
	Resume   string                    `json:"resume"`
}

// Only the one daemon writes exit records; readers see an old or new complete file.
type codexExitStore struct {
	dir string
	mu  sync.Mutex
}

func (s *codexExitStore) path(id string) string {
	return filepath.Join(s.dir, "codex-exits", id+".json")
}
func validExitOperation(op codexExitOperation) bool {
	t := op.Target
	if !resumeall.RecoveryToken.MatchString(op.ID) || op.Deadline.IsZero() || op.Resume != harnesskit.ResumeFor("codex", t.Thread) {
		return false
	}
	if !harnessrt.ExitStageActive(op.Stage) && op.Stage != "completed" && op.Stage != "failed" && op.Stage != "uncertain" {
		return false
	}
	if !harnessrt.ExitStageActive(op.Stage) && op.Result == "" {
		return false
	}
	if t.Binding == "" || t.Session < 1 || t.Session > statedir.MaxSession || harnessrt.CheckThreadID(t.Thread) != nil || t.Owner.Pid <= 1 || t.Owner.Start <= 0 || t.Turn == "" || !whatsapp.GroupIDPattern.MatchString(t.Group) || !filepath.IsAbs(t.Home) || !filepath.IsAbs(t.Rollout) || !terminals.PaneReadable(t.Pane) || t.Pane.Pane == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Join(t.Home, "sessions"), t.Rollout)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return strings.HasPrefix(filepath.Base(t.Rollout), "rollout-") && strings.HasSuffix(t.Rollout, "-"+t.Thread+".jsonl")
}

func (s *codexExitStore) load(id string) (codexExitOperation, error) {
	var op codexExitOperation
	if !resumeall.RecoveryToken.MatchString(id) {
		return op, errors.New("invalid Codex exit operation id")
	}
	st, err := os.Lstat(s.path(id))
	if err != nil {
		return op, err
	}
	if !st.Mode().IsRegular() {
		return op, errors.New("Codex exit record is not a plain file")
	}
	raw, err := os.ReadFile(s.path(id))
	if err != nil {
		return op, err
	}
	if err := json.Unmarshal(raw, &op); err != nil {
		return op, err
	}
	if op.ID != id || !validExitOperation(op) {
		return op, errors.New("invalid or incomplete Codex exit record")
	}
	return op, nil
}

func (s *codexExitStore) all() ([]codexExitOperation, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "codex-exits"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ops []codexExitOperation
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		op, err := s.load(strings.TrimSuffix(entry.Name(), ".json"))
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, nil
}

func (s *codexExitStore) write(op codexExitOperation) error {
	if !validExitOperation(op) {
		return errors.New("invalid Codex exit transition")
	}
	root := filepath.Join(s.dir, "codex-exits")
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(root, ".exit-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := json.NewEncoder(f).Encode(op); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.path(op.ID))
}

func (s *codexExitStore) admit(target harnessrt.CodexExitTarget, now time.Time) (codexExitOperation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ops, err := s.all()
	if err != nil {
		return codexExitOperation{}, err
	}
	for _, op := range ops {
		t := op.Target
		if harnessrt.ExitStageActive(op.Stage) && t.Session == target.Session && t.Owner == target.Owner && t.Thread == target.Thread && t.Home == target.Home && t.Group == target.Group {
			return op, nil
		}
	}
	id, err := resumeall.NewRecoveryToken()
	if err != nil {
		return codexExitOperation{}, err
	}
	op := codexExitOperation{ID: id, Target: target, Deadline: now.Add(120 * time.Second), Stage: "pending", Resume: harnesskit.ResumeFor("codex", target.Thread)}
	return op, s.write(op)
}

func (s *codexExitStore) move(id, from, to, result string) (codexExitOperation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, err := s.load(id)
	if err != nil {
		return op, err
	}
	allowed := map[string]string{"pending": "closing failed", "closing": "closed failed uncertain", "closed": "quitting uncertain", "quitting": "completed uncertain"}
	if op.Stage != from || !strings.Contains(" "+allowed[from]+" ", " "+to+" ") {
		return op, fmt.Errorf("Codex exit cannot move from %s to %s", op.Stage, to)
	}
	op.Stage, op.Result = to, result
	return op, s.write(op)
}
