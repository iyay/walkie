package workspaces

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"walkie/internal/statedir"
)

// Update applies change to a workspace record as it stands now, so a save never writes
// back a copy read before another writer got there: a worker registers itself while a launch
// runs, and a stop or a delegation may land in the same window.
func Update(state, id string, change func(*Workspace)) (Workspace, error) {
	return UpdateCheck(state, id, func(w *Workspace) error { change(w); return nil })
}

// UpdateCheck is Update for a change that may refuse; a refusal saves nothing.
// A short lock holds off other processes between the read and the save, so neither write is lost.
func UpdateCheck(state, id string, change func(*Workspace) error) (Workspace, error) {
	unlock, err := LockFile(state, id, ".lock")
	if err != nil {
		return Workspace{}, err
	}
	defer unlock()
	w, err := LoadIn(state, id)
	if err != nil {
		return Workspace{}, err
	}
	if err := change(&w); err != nil {
		return Workspace{}, err
	}
	if err := SaveIn(state, w); err != nil {
		return Workspace{}, err
	}
	return w, nil
}

// IDPattern is the only shape an id may take, checked before it names a file. A
// record can then never sit outside the state folder.
var IDPattern = regexp.MustCompile(`^ws_[0-9a-f]{16}$`)

// DirName holds one file per workspace under the state folder.
const DirName = "workspaces"

// LaunchFile holds the launch token a managed worker session was started with.
const LaunchFile = "launch"

// File is the session file that keeps the workspace a session was bound to.
const File = "workspace"

// For resolves the workspace a folder belongs to. Git decides it by the common
// directory, so a subdirectory, a symlink alias and a linked worktree land on one workspace,
// while separate clones stay apart. Outside Git the canonical folder is the identity.
func For(dir string) (Workspace, error) {
	canon, err := CanonicalDir(dir)
	if err != nil {
		return Workspace{}, err
	}
	if common := gitCommonDir(canon); common != "" {
		root := MainRepoRoot(canon)
		if root == "" {
			root = canon
		}
		return New(common, root, "git")
	}
	return New(canon, canon, "dir")
}

// New builds the record of one project. The id is a hash of the identity key, which
// is stable across restarts and never exposed as a path.
func New(key, root, kind string) (Workspace, error) {
	canonRoot, err := CanonicalDir(root)
	if err != nil {
		return Workspace{}, err
	}
	sum := sha256.Sum256([]byte(key))
	return Workspace{
		ID:   "ws_" + hex.EncodeToString(sum[:8]),
		Root: canonRoot,
		Name: CleanProject(filepath.Base(canonRoot)),
		Kind: kind,
	}, nil
}

// CanonicalDir is the folder with its symlinks resolved and made absolute, so two names for
// one folder never become two workspaces.
func CanonicalDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return storedCase(real), nil
}

// darwinGetPath is F_GETPATH from the macOS fcntl header. The syscall package does not name
// it, and the number means something else on other systems.
const darwinGetPath = 50

// storedCase is the path spelled the way the disk keeps it. A Mac volume often ignores case,
// so "bati" and "Bati" open one folder; asking the kernel for the open folder's path gives
// one spelling for both. On other systems, or when the folder cannot be opened, the path
// stays as it came in.
func storedCase(path string) string {
	if runtime.GOOS != "darwin" {
		return path
	}
	f, err := os.Open(path)
	if err != nil {
		return path
	}
	defer f.Close()
	// The kernel writes at most MAXPATHLEN bytes, which is 1024 on macOS.
	buf := make([]byte, 1024)
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), darwinGetPath, uintptr(unsafe.Pointer(&buf[0]))); errno != 0 {
		return path
	}
	n := bytes.IndexByte(buf, 0)
	if n <= 0 {
		return path
	}
	return string(buf[:n])
}

// gitCommonDir is the .git folder every worktree of one repository shares, empty outside Git.
// A linked worktree's own git dir sits inside the main one, so the common dir is the identity.
func gitCommonDir(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--git-common-dir").Output()
	if err != nil {
		return ""
	}
	common := strings.TrimSpace(string(out))
	if common == "" {
		return ""
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	if real, err := filepath.EvalSymlinks(common); err == nil {
		return storedCase(real)
	}
	return filepath.Clean(common)
}

// PathIn is the file one record lives in. The id is checked first, so a broken or
// hostile id is refused instead of reaching the disk.
func PathIn(dir, id string) (string, error) {
	if !IDPattern.MatchString(id) {
		return "", fmt.Errorf("bad workspace id %q", id)
	}
	return filepath.Join(dir, DirName, id+".json"), nil
}

// workspaceSaveMu keeps this process's own saves from sharing one temp name.
var workspaceSaveMu sync.Mutex

// SaveIn writes one record whole: a temp file renamed over the old one. A crash
// leaves the old record or the new one, never half of either, and a leftover temp file is
// ignored.
func SaveIn(dir string, w Workspace) error {
	path, err := PathIn(dir, w.ID)
	if err != nil {
		return err
	}
	if w.Root == "" || w.Name == "" {
		return fmt.Errorf("workspace %s has no root or name", w.ID)
	}
	data, err := json.Marshal(w)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	workspaceSaveMu.Lock()
	defer workspaceSaveMu.Unlock()
	tmp := fmt.Sprintf("%s.tmp-%d", path, os.Getpid())
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// LoadIn reads one record. A missing or broken record is an error: the caller keeps
// the binding it already has rather than moving the session somewhere else.
func LoadIn(dir, id string) (Workspace, error) {
	path, err := PathIn(dir, id)
	if err != nil {
		return Workspace{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Workspace{}, err
	}
	// Legacy names are accepted only here; every later save uses dispatcher keys.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return Workspace{}, fmt.Errorf("workspace %s is unreadable: %w", id, err)
	}
	for _, old := range []string{"coordinator", "coordinator_session", "coordinator_terminal", "coordinator_pid", "coordinator_start", "coordinator_stage", "coordinator_place"} {
		legacy, exists := fields[old]
		if !exists {
			continue
		}
		key := strings.Replace(old, "coordinator", "dispatcher", 1)
		if current, present := fields[key]; present {
			var a, b any
			legacyDecoder := json.NewDecoder(bytes.NewReader(legacy))
			legacyDecoder.UseNumber()
			if err := legacyDecoder.Decode(&a); err != nil {
				return Workspace{}, err
			}
			currentDecoder := json.NewDecoder(bytes.NewReader(current))
			currentDecoder.UseNumber()
			if err := currentDecoder.Decode(&b); err != nil {
				return Workspace{}, err
			}
			if !reflect.DeepEqual(a, b) {
				return Workspace{}, fmt.Errorf("workspace %s has conflicting %s and %s", id, old, key)
			}
		} else {
			fields[key] = legacy
		}
		delete(fields, old)
	}

	// A legacy launch stage must not bypass canonical presence or uncertainty checks.
	if raw, exists := fields["launch_stage"]; exists {
		var oldStage string
		if err := json.Unmarshal(raw, &oldStage); err != nil {
			return Workspace{}, fmt.Errorf("workspace %s has an unreadable launch stage: %w", id, err)
		}
		role, stage, _ := strings.Cut(oldStage, "-")
		if statedir.CanonicalRole(role) == "dispatcher" {
			if raw, present := fields["dispatcher_stage"]; present {
				var current string
				if err := json.Unmarshal(raw, &current); err != nil {
					return Workspace{}, err
				}
				if current != stage {
					return Workspace{}, fmt.Errorf("workspace %s has conflicting dispatcher_stage and launch_stage", id)
				}
			}
			fields["dispatcher_stage"], _ = json.Marshal(stage)
			delete(fields, "launch_stage")
		}
	}
	data, err = json.Marshal(fields)
	if err != nil {
		return Workspace{}, err
	}
	var w Workspace
	if err := json.Unmarshal(data, &w); err != nil {
		return Workspace{}, fmt.Errorf("workspace %s is unreadable: %w", id, err)
	}
	// A record from an older build keeps its guard: its one stage becomes the role's stage, so
	// an unresolved launch or a detached dispatcher is never read as a fresh workspace.
	if w.DispatcherStage == "" && w.OldWorkerStage == "" && w.LaunchStage != "" {
		role, stage, _ := strings.Cut(w.LaunchStage, "-")
		switch role {
		case "worker":
			w.OldWorkerStage = stage
		}
	}
	w.LaunchStage = ""
	// The one worker an older build recorded becomes the first entry of the list. The old
	// fields are emptied here, so the next save writes the list only and this runs once.
	if w.OldWorkerTerminal != "" || w.OldWorkerSession != 0 || w.OldWorkerStage != "" {
		w.Workers = append(slices.Clone(w.Workers), WorkerEntry{
			Launch: "old", Session: w.OldWorkerSession, Terminal: w.OldWorkerTerminal,
			Stage: w.OldWorkerStage, Harness: w.Dispatcher, PID: w.OldWorkerPID, Start: w.OldWorkerStart,
		})
	}
	w.OldWorkerTerminal, w.OldWorkerSession, w.OldWorkerStage, w.OldWorkerPID, w.OldWorkerStart = "", 0, "", 0, 0
	if w.ID != id || w.Root == "" || w.Name == "" {
		return Workspace{}, fmt.Errorf("workspace %s does not match its record", id)
	}
	return w, nil
}

// ErrRemoving is the refusal every way into a workspace gives while `workspace remove` runs on
// it. One text, so a person sees the same words whichever door they tried.
func ErrRemoving(id string) error {
	return fmt.Errorf("workspace %s is being removed", id)
}

// LockFileCtx takes one lock file next to a workspace record and stops waiting when ctx
// ends. A launch can hold the lock for minutes, and a /new runs under ten seconds, so its wait
// must end with its own context instead of outliving it.
func LockFileCtx(ctx context.Context, state, id, suffix string) (func(), error) {
	path, err := PathIn(state, id)
	if err != nil {
		return nil, err
	}
	return statedir.LockPathCtx(ctx, path+suffix, "workspace "+id)
}

// LockFile takes one lock file next to a workspace record and waits for its holder.
func LockFile(state, id, suffix string) (func(), error) {
	path, err := PathIn(state, id)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path+suffix, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("cannot open the lock of workspace %s: %w", id, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("cannot take the lock of workspace %s: %w", id, err)
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
