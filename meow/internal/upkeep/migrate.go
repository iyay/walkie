package upkeep

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

// Moving a walkie installation from the old setup to this application is a backup, a
// boundary, and a rollback path. Nothing here deletes the user's data: a step that fails
// leaves every recoverable file where it was.

// migrate backs up a walkie installation before this application takes it over.
func migrate(c *clienv.Env, opts MigrateOptions) (MigrationState, error) {
	seams := MigrationSeamsReal()
	return MigrateWith(opts, seams, c)
}

// MigrateWith is migrate with its outside facts named.
func MigrateWith(opts MigrateOptions, seams MigrationSeams, c *clienv.Env) (MigrationState, error) {
	from := strings.TrimSpace(opts.From)
	if from == "" {
		from = c.Dir
	}
	if _, err := CheckStateFolder(from); err != nil {
		return MigrationState{}, fmt.Errorf("%w: %v", ErrMigrationRefused, err)
	}
	// A watched session is a writer: a consistent backup needs every writer stopped first.
	if watched := watching.WatchedSessions(c); len(watched) > 0 {
		return MigrationState{}, fmt.Errorf("%w: session %d is watched; stop it with walkie stop %d first", ErrMigrationRefused, watched[0], watched[0])
	}
	// The daemon holds its lock from start to exit, also while its socket is not up yet or
	// already gone, so the lock says whether it is stopped. Holding it keeps a daemon from
	// starting while the backup runs. An error that is not "held" cannot tell, so it refuses too.
	release, err := platform.HoldStoppedDaemon(from)
	if err != nil {
		return MigrationState{}, fmt.Errorf("%w: the walkie daemon is running on %s; stop it before migrating (%v)", ErrMigrationRefused, from, err)
	}
	defer release()
	if seams.DaemonRunning(from) {
		return MigrationState{}, fmt.Errorf("%w: the walkie daemon is running on %s; stop it before migrating", ErrMigrationRefused, from)
	}
	backupDir := strings.TrimSpace(opts.BackupDir)
	if backupDir == "" {
		backupDir = filepath.Dir(from)
	}
	// The backup must not live inside the folder it copies: a restore would then restore it.
	if Inside(from, backupDir) {
		return MigrationState{}, fmt.Errorf("%w: the backup folder %s is inside the state folder", ErrMigrationRefused, backupDir)
	}
	size, err := FolderSize(from)
	if err != nil {
		return MigrationState{}, err
	}
	// The folder is made first: the free space is read on the folder itself, and a new one
	// has nothing to read until it exists.
	if err := os.MkdirAll(backupDir, 0700); err != nil {
		return MigrationState{}, err
	}
	if seams.FreeSpace != nil {
		free, err := seams.FreeSpace(backupDir)
		if err != nil {
			return MigrationState{}, fmt.Errorf("%w: cannot read free space: %v", ErrMigrationRefused, err)
		}
		// The archive is a copy, and a restore needs room for it again.
		if free < size*2 {
			return MigrationState{}, fmt.Errorf("%w: %d bytes free, a %d byte state needs twice that", ErrMigrationRefused, free, size)
		}
	}
	stamp := seams.Now().UTC().Format("20060102T150405Z")
	// Joined by hand: filepath.Join would clean a .. part as text, and the archive would
	// land in a folder other than the one that was checked.
	archive := backupDir + string(os.PathSeparator) + "walkie-backup-" + stamp + ".tar.gz"
	if err := WriteBackup(from, archive); err != nil {
		os.Remove(archive)
		os.Remove(archive + ".part")
		return MigrationState{}, fmt.Errorf("the backup failed: %v", err)
	}
	// The record must still work from any working folder, so it names the real places, not
	// the words the user typed. When a real path cannot be found, no record will point at
	// the new archive, so it goes.
	realArchive, err := ResolvedPath(archive)
	if err != nil {
		os.Remove(archive)
		return MigrationState{}, fmt.Errorf("the backup was not kept: cannot find the real path of %s: %v", archive, err)
	}
	realFrom, err := ResolvedPath(from)
	if err != nil {
		os.Remove(archive)
		return MigrationState{}, fmt.Errorf("the backup was not kept: cannot find the real path of %s: %v", from, err)
	}
	state := MigrationState{Version: 1, From: realFrom, To: opts.To, Backup: realArchive, At: seams.Now().UTC().Format(time.RFC3339)}
	if state.To == "" {
		state.To = c.Dir
	}
	data, err := json.Marshal(state)
	if err != nil {
		return state, err
	}
	// The record goes into the state folder: it is the migration's own memory.
	if err := statedir.WriteFile(filepath.Join(c.Dir, ActivationFile), string(data)+"\n"); err != nil {
		return state, err
	}
	return state, nil
}

// MigrateCommand backs up an old installation, so this application can take it over.
func MigrateCommand(c *clienv.Env, args []string) int {
	opts := MigrateOptions{From: c.Dir, To: c.Dir}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--from":
			if i+1 >= len(args) {
				fmt.Fprint(c.Err, "usage: walkie migrate [--from <state>] [--backup <dir>]\n")
				return 2
			}
			i++
			opts.From = args[i]
		case "--backup":
			if i+1 >= len(args) {
				fmt.Fprint(c.Err, "usage: walkie migrate [--from <state>] [--backup <dir>]\n")
				return 2
			}
			i++
			opts.BackupDir = args[i]
		default:
			fmt.Fprint(c.Err, "usage: walkie migrate [--from <state>] [--backup <dir>]\n")
			return 2
		}
	}
	state, err := migrate(c, opts)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie migrate: %v\n", err)
		return 1
	}
	fmt.Fprintf(c.Out, "backup: %s\n", state.Backup)
	fmt.Fprintf(c.Out, "state: %s\n", state.To)
	fmt.Fprintln(c.Out, "run walkie setup <phone> once the old watchers are stopped, then this installation owns the state")
	return 0
}

// Recover puts a walkie installation back. Before activation it restores the backup. After
// activation it refuses to overwrite live state, because that state may hold messages and a
// pairing the backup never saw.
func Recover(c *clienv.Env, opts RecoverOptions) (string, string, error) {
	return RecoverWith(opts, MigrationSeamsReal(), c)
}

// RecoverWith is Recover with its outside facts named.
func RecoverWith(opts RecoverOptions, seams MigrationSeams, c *clienv.Env) (string, string, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		dir = c.Dir
	}
	// A trailing slash from tab completion would make the swap below rename a folder into
	// itself.
	dir = filepath.Clean(dir)
	// A restore cut short is finished first, so this one starts from the real state.
	if note, err := FinishCutRestore(dir); err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrMigrationRefused, err)
	} else if note != "" && c.Err != nil {
		fmt.Fprintln(c.Err, note)
	}
	// A linked state folder is restored where the link points, so the link keeps working,
	// and every check below looks at the real folder.
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	// A broken record is checked first: its message is the one that tells the user what to
	// do, and --backup must not get past it.
	state, recordErr := ReadMigrationState(dir)
	// Only a missing record goes on. One that is there but cannot be read may say activated,
	// so nothing may restore over it.
	if recordErr != nil && !os.IsNotExist(recordErr) {
		return "", "", fmt.Errorf("%w: %v", ErrMigrationRefused, recordErr)
	}
	// The restore swaps the whole folder out and deletes it, so it must be walkie's state,
	// never a folder a wrong --dir happened to name. A missing or empty folder has nothing
	// to lose.
	if _, statErr := os.Lstat(dir); statErr == nil {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
			if _, err := CheckStateFolder(dir); err != nil {
				if recordErr == nil && !statedir.FileExists(filepath.Join(dir, "self")) {
					// The migration read another folder and left it as it was. A restore here
					// would copy that account's keys into a second folder, and two daemons
					// could then use one WhatsApp device.
					return "", "", fmt.Errorf("%w: this folder holds only the migration record; the old folder %s was never changed, and the old installation can keep using it", ErrMigrationRefused, state.From)
				}
				return "", "", fmt.Errorf("%w: %v", ErrMigrationRefused, err)
			}
		}
	}
	// A watcher and the daemon hold the state files open: a restore under them would mix
	// old and new files, or break the db.
	if watched := watching.WatchedSessions(&clienv.Env{Dir: dir}); len(watched) > 0 {
		return "", "", fmt.Errorf("%w: session %d is watched; stop it with walkie stop %d first", ErrMigrationRefused, watched[0], watched[0])
	}
	// Held for the whole restore, for the same reason as in migrate.
	release, err := platform.HoldStoppedDaemon(dir)
	if err != nil {
		return "", "", fmt.Errorf("%w: the walkie daemon is running on %s; stop it before recovering (%v)", ErrMigrationRefused, dir, err)
	}
	defer release()
	if seams.DaemonRunning(dir) {
		return "", "", fmt.Errorf("%w: the walkie daemon is running on %s; stop it before recovering", ErrMigrationRefused, dir)
	}
	if recordErr != nil && opts.Backup == "" {
		return "", "", fmt.Errorf("%w: no migration was recorded in %s", ErrMigrationRefused, dir)
	}
	if state.Activated {
		return "", "", fmt.Errorf("%w: the new application already connected; restoring %s over live state would lose messages and pairing", ErrMigrationRefused, state.Backup)
	}
	// An uncertain handoff still needs newer metadata than the backup holds, so no watcher
	// may be restored against it: the attempt has to be resolved first.
	if n := FirstUncertainSession(dir); n > 0 {
		return "", "", fmt.Errorf("%w: session %d has an unresolved handoff; resolve it with walkie replies %d before rolling back", ErrMigrationRefused, n, n)
	}
	backup := strings.TrimSpace(opts.Backup)
	if backup == "" {
		backup = state.Backup
	}
	if _, err := os.Stat(backup); err != nil {
		return "", "", fmt.Errorf("the backup %s is gone", backup)
	}
	// The live folder is swapped out whole, so a backup inside it would go with it.
	if Inside(dir, backup) {
		return "", "", fmt.Errorf("%w: the backup %s is inside the state folder", ErrMigrationRefused, backup)
	}
	leftover, err := RestoreBackup(backup, dir)
	if err != nil {
		return "", "", err
	}
	return backup, leftover, nil
}

// RecoverCommand restores a walkie installation from its backup.
func RecoverCommand(c *clienv.Env, args []string) int {
	opts := RecoverOptions{Dir: c.Dir}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--backup":
			if i+1 >= len(args) {
				fmt.Fprint(c.Err, "usage: walkie recover [--backup <archive>] [--dir <state>]\n")
				return 2
			}
			i++
			opts.Backup = args[i]
		case "--dir":
			if i+1 >= len(args) {
				fmt.Fprint(c.Err, "usage: walkie recover [--backup <archive>] [--dir <state>]\n")
				return 2
			}
			i++
			opts.Dir = args[i]
		default:
			fmt.Fprint(c.Err, "usage: walkie recover [--backup <archive>] [--dir <state>]\n")
			return 2
		}
	}
	backup, leftover, err := Recover(c, opts)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie recover: %v\n", err)
		return 1
	}
	if leftover != "" {
		fmt.Fprintf(c.Err, "walkie recover: warning: %s holds a copy of the old state; you can delete it\n", leftover)
	}
	fmt.Fprintf(c.Out, "restored from %s\n", backup)
	return 0
}
