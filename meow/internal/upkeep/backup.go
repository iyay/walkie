package upkeep

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/platform"
	"walkie/internal/releases"
	"walkie/internal/statedir"
)

// MigrationSeams are the outside facts a migration needs. A test replaces them.
type MigrationSeams struct {
	Now       func() time.Time
	FreeSpace func(dir string) (int64, error)
	// daemonRunning says whether a daemon answers on this state folder's socket.
	DaemonRunning func(dir string) bool
}

// MigrationSeamsReal is the machine.
func MigrationSeamsReal() MigrationSeams {
	return MigrationSeams{
		Now:       time.Now,
		FreeSpace: FreeSpaceAt,
		DaemonRunning: func(dir string) bool {
			return platform.ProbeDaemon(context.Background(), filepath.Join(dir, "meow.sock"))
		},
	}
}

// FreeSpaceAt is the free bytes on the filesystem holding dir.
func FreeSpaceAt(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// MigrateOptions is one migration request.
type MigrateOptions struct {
	// From is the old setup's state folder, To the one this application will use. They are
	// allowed to be the same folder: keeping the location is the safe default.
	From, To string
	// BackupDir is where the backup archive goes. Empty means beside the state folder.
	BackupDir string
}

// ErrMigrationRefused is a migration that must not start.
var ErrMigrationRefused = errors.New("migration refused")

// FolderSize is the bytes a folder holds.
func FolderSize(dir string) (int64, error) {
	var total int64
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total, err
}

// skippedFromBackup are files that describe a running process, not the user's data.
var skippedFromBackup = map[string]bool{
	"meow.sock":       true,
	"lifecycle.lock":  true,
	"daemon.lock":     true,
	"watch.pid":       true,
	"sleep.pid":       true,
	"daemon.log":      true,
	"meow.err":        true,
	"inbox.jsonl":     false, // the inbox is data, not a process
	"lifecycle.lock2": true,
}

// WriteBackup writes one consistent archive of a state folder. A failure leaves no partial
// archive behind, and the state is untouched: nothing here deletes or moves user data.
func WriteBackup(from, archive string) error {
	tmp := archive + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	err = filepath.Walk(from, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if skippedFromBackup[info.Name()] {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// A socket or a link is a running process or a jump: neither belongs in a backup.
		if info.Mode()&os.ModeSocket != 0 || info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			header.Name += "/"
		}
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		src, err := os.Open(path)
		if err != nil {
			return err
		}
		_, err = io.Copy(tw, src)
		src.Close()
		return err
	})
	if err == nil {
		err = tw.Close()
	}
	if closeErr := gz.Close(); err == nil {
		err = closeErr
	}
	if syncErr := f.Sync(); err == nil {
		err = syncErr
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, archive); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Chmod(archive, 0600)
}

// RecoverOptions is one rollback request.
type RecoverOptions struct {
	// Backup is the archive to restore, empty to use the recorded one.
	Backup string
	// Dir is the state folder to restore into.
	Dir string
}

// FirstUncertainSession is the first session whose handoff nobody could confirm, 0 when
// every attempt is settled.
func FirstUncertainSession(dir string) int {
	store := delivery.NewStore(dir)
	for n := 1; n <= statedir.MaxSession; n++ {
		if store.Uncertain(n) > 0 {
			return n
		}
	}
	return 0
}

// RestoreBackup unpacks a backup into a state folder, refusing anything unsafe.
// It unpacks beside the live folder first and swaps only a whole restore in, so a failed
// unpack leaves the live folder as it was, and no file written after the backup survives.
func RestoreBackup(archive, dir string) (string, error) {
	parent, base := filepath.Dir(dir), filepath.Base(dir)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", err
	}
	fresh, err := os.MkdirTemp(parent, "."+base+".restore-")
	if err != nil {
		return "", err
	}
	// A backup is not a release: its size is whatever the state was, so the release cap
	// does not apply.
	if err := releases.ExtractLimited(archive, fresh, math.MaxInt64); err != nil {
		os.RemoveAll(fresh)
		return "", err
	}
	// The migration record was written after the backup, so the backup lacks it. It moves
	// across, or the restored folder would forget the migration and its activation guard.
	if data, err := os.ReadFile(filepath.Join(dir, ActivationFile)); err == nil {
		if err := statedir.WriteFile(filepath.Join(fresh, ActivationFile), string(data)); err != nil {
			os.RemoveAll(fresh)
			return "", err
		}
	}
	old := fresh + ".old"
	if err := RenameDir(dir, old); err != nil && !os.IsNotExist(err) {
		os.RemoveAll(fresh)
		return "", err
	}
	if err := RenameDir(fresh, dir); err != nil {
		// Put the live folder back, so a failed swap loses nothing.
		if backErr := RenameDir(old, dir); backErr != nil && !os.IsNotExist(backErr) {
			// Both moves failed. Both folders stay as they are, because a later start-up
			// step finishes the restore from exactly this pair. Say where they are.
			return "", fmt.Errorf("the restore could not finish (%v), and the live state could not be moved back: the live state is in %s and the unpacked backup is in %s", err, old, fresh)
		}
		os.RemoveAll(fresh)
		return "", err
	}
	// The restore is done. An old copy that will not go away only costs disk, so it is no
	// reason to call the restore a failure. Hand its name back so the user can delete it.
	if err := RemoveDir(old); err != nil {
		return old, nil
	}
	return "", nil
}

// RemoveDir drops the state folders of a restore. It is a variable only so a test can make
// it fail.
var RemoveDir = os.RemoveAll
