package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/platform"
	"walkie/internal/releases"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
	"walkie/internal/watching"
)

// legacyState writes a small old installation: the account, the db, a group, a session queue
// and a socket left by a dead process.
func legacyState(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	must := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	must(filepath.Join(dir, "self"), "62800000001\n")
	must(filepath.Join(dir, "meow.db"), "sqlite")
	must(filepath.Join(dir, "groups"), "120363000000000001@g.us\n")
	must(filepath.Join(dir, "sessions", "1", "label"), "work\n")
	must(filepath.Join(dir, "sessions", "1", "queue.jsonl"), `{"n":1,"id":"m1"}`+"\n")
	must(filepath.Join(dir, "sessions", "1", "watch.pid"), "999999\n")
	must(filepath.Join(dir, "lifecycle.lock"), "")
	return dir
}

// backupEntries lists what one backup archive holds.
func backupEntries(t *testing.T, archive string) []string {
	t.Helper()
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	var names []string
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return names
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, strings.TrimSuffix(hdr.Name, "/"))
	}
}

func TestMigrationRecoveryBacksUpEverythingItNeeds(t *testing.T) {
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	opts := upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}
	seams := upkeep.MigrationSeams{
		Now:           func() time.Time { return time.Date(2026, 10, 28, 10, 0, 0, 0, time.UTC) },
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	state, err := upkeep.MigrateWith(opts, seams, &c.Env)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if state.Backup == "" || state.Activated {
		t.Fatalf("migration state %+v", state)
	}
	// The pairing, the database, the groups, the session queue and the settings are all in.
	entries := backupEntries(t, state.Backup)
	joined := strings.Join(entries, "\n")
	for _, want := range []string{"self", "meow.db", "groups", "sessions/1/label", "sessions/1/queue.jsonl"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("backup lacks %s; has %v", want, entries)
		}
	}
	// A pid file and a lock describe a process, not the user's data.
	for _, bad := range []string{"watch.pid", "lifecycle.lock"} {
		if strings.Contains(joined, bad) {
			t.Fatalf("backup holds %s", bad)
		}
	}
	// The archive is private, and it is the one the state folder records.
	if st, err := os.Stat(state.Backup); err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("backup mode: %v", err)
	}
	recorded, err := upkeep.ReadMigrationState(dir)
	if err != nil || recorded.Backup != state.Backup {
		t.Fatalf("recorded migration %+v %v", recorded, err)
	}
}

func TestMigrationRecoveryRefusesWhatItCannotBackUp(t *testing.T) {
	// A watched session is a writer.
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	must := func(path, body string) {
		t.Helper()
		os.MkdirAll(filepath.Dir(path), 0700)
		os.WriteFile(path, []byte(body), 0600)
	}
	must(filepath.Join(dir, "sessions", "1", "watch.lease"), `{"pid":`+fmt.Sprint(os.Getpid())+`,"beat":`+fmt.Sprint(time.Now().Unix())+`}`)
	oldNow, oldIdentity := platform.LeaseNow, clienv.LeaseIdentity
	platform.LeaseNow = time.Now
	clienv.LeaseIdentity = func(int) (string, bool) { return "", false }
	oldAlive := statedir.ProcessAliveFunc
	statedir.ProcessAliveFunc = func(int) bool { return true }
	// Put the real process check back, or later tests see every pid as alive.
	t.Cleanup(func() {
		platform.LeaseNow, clienv.LeaseIdentity = oldNow, oldIdentity
		statedir.ProcessAliveFunc = oldAlive
	})
	seams := upkeep.MigrationSeams{Now: time.Now, FreeSpace: func(string) (int64, error) { return 1 << 30, nil }, DaemonRunning: func(string) bool { return false }}
	if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}, seams, &c.Env); err == nil || !strings.Contains(err.Error(), "watched") {
		t.Fatalf("watched session: %v", err)
	}

	// A running daemon writes the state.
	quiet := legacyState(t)
	seams.DaemonRunning = func(string) bool { return true }
	if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: quiet, To: quiet, BackupDir: t.TempDir()}, seams, &clienv.Env{Dir: quiet}); err == nil || !strings.Contains(err.Error(), "daemon is running") {
		t.Fatalf("running daemon: %v", err)
	}

	// A folder with no account file has no known owner.
	ownerless := t.TempDir()
	seams.DaemonRunning = func(string) bool { return false }
	if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: ownerless, To: ownerless, BackupDir: t.TempDir()}, seams, &clienv.Env{Dir: ownerless}); err == nil || !strings.Contains(err.Error(), "no account file") {
		t.Fatalf("ownerless: %v", err)
	}

	// A link is not a state folder.
	target := legacyState(t)
	link := filepath.Join(t.TempDir(), "state")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: link, To: link, BackupDir: t.TempDir()}, seams, &clienv.Env{Dir: link}); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("link: %v", err)
	}

	// Too little room leaves nothing behind.
	tight := legacyState(t)
	seams.FreeSpace = func(string) (int64, error) { return 1, nil }
	if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: tight, To: tight, BackupDir: t.TempDir()}, seams, &clienv.Env{Dir: tight}); err == nil || !strings.Contains(err.Error(), "bytes free") {
		t.Fatalf("no room: %v", err)
	}
	// A backup inside the state folder is refused: a restore would restore it too.
	seams.FreeSpace = func(string) (int64, error) { return 1 << 30, nil }
	if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: tight, To: tight, BackupDir: filepath.Join(tight, "backups")}, seams, &clienv.Env{Dir: tight}); err == nil || !strings.Contains(err.Error(), "inside the state folder") {
		t.Fatalf("backup inside state: %v", err)
	}
}

func TestMigrationRecoveryRestoresBeforeAndAfterActivation(t *testing.T) {
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	opts := upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	state, err := upkeep.MigrateWith(opts, seams, &c.Env)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Before activation the backup is the truth: it restores.
	victim := filepath.Join(dir, "sessions", "1", "queue.jsonl")
	if err := os.Remove(victim); err != nil {
		t.Fatal(err)
	}
	if _, _, err := upkeep.Recover(&c.Env, upkeep.RecoverOptions{Dir: dir}); err != nil {
		t.Fatalf("recover before activation: %v", err)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("the restored state lacks the queue: %v", err)
	}

	// After activation the live state may hold newer messages and pairing: no overwrite.
	if err := upkeep.MarkActivated(dir); err != nil {
		t.Fatal(err)
	}
	if _, _, err := upkeep.Recover(&c.Env, upkeep.RecoverOptions{Dir: dir}); err == nil || !strings.Contains(err.Error(), "would lose") {
		t.Fatalf("recover after activation: %v", err)
	}
	// A recorded backup that is gone is a refusal, not a crash.
	os.Remove(state.Backup)
	if _, _, err := upkeep.Recover(&c.Env, upkeep.RecoverOptions{Dir: t.TempDir(), Backup: state.Backup}); err == nil || !strings.Contains(err.Error(), "is gone") {
		t.Fatalf("missing backup: %v", err)
	}
}

func TestMigrationRecoveryBlocksUncertainHandoffs(t *testing.T) {
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	store := delivery.NewStore(dir)
	if err := os.MkdirAll(c.SessionDir(1), 0700); err != nil {
		t.Fatal(err)
	}
	if err := store.Begin(delivery.Record{Session: 1, Source: "m1", Group: "g", Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Mark(1, "m1", delivery.AdmissionUncertain, "no answer"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := upkeep.Recover(&c.Env, upkeep.RecoverOptions{Dir: dir, Backup: filepath.Join(dir, "b.tar.gz")}); err == nil || !strings.Contains(err.Error(), "unresolved handoff") {
		t.Fatalf("uncertain handoff: %v", err)
	}
}

func TestRecoverOnlyIntoAStoppedFolderWholeOrNotAtAll(t *testing.T) {
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}, seams, &c.Env); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// The daemon wrote after the backup: a new log, a new session and a changed db.
	wal := filepath.Join(dir, "meow.db-wal")
	os.WriteFile(wal, []byte("newer"), 0600)
	newer := filepath.Join(dir, "sessions", "2", "label")
	os.MkdirAll(filepath.Dir(newer), 0700)
	os.WriteFile(newer, []byte("later\n"), 0600)
	os.WriteFile(filepath.Join(dir, "meow.db"), []byte("changed"), 0600)
	unchanged := func(step string) {
		t.Helper()
		if data, _ := os.ReadFile(filepath.Join(dir, "meow.db")); string(data) != "changed" {
			t.Fatalf("%s: the live db was touched: %q", step, data)
		}
	}

	// A running daemon holds the db open: no restore under it.
	seams.DaemonRunning = func(string) bool { return true }
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: dir}, seams, &c.Env); err == nil || !strings.Contains(err.Error(), "daemon") {
		t.Fatalf("running daemon: %v", err)
	}
	unchanged("running daemon")
	seams.DaemonRunning = func(string) bool { return false }

	// A watched session is a writer too.
	old := platform.ProcessCommand
	platform.ProcessCommand = func(int) string { return "walkie watch 1" }
	t.Cleanup(func() { platform.ProcessCommand = old })
	if err := watching.WriteLease(&c.Env, 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: dir}, seams, &c.Env); err == nil || !strings.Contains(err.Error(), "watched") {
		t.Fatalf("watched session: %v", err)
	}
	unchanged("watched session")
	watching.ClearLease(&c.Env, 1)

	// A backup that cannot be unpacked leaves the live folder as it was.
	bad := filepath.Join(t.TempDir(), "bad.tar.gz")
	os.WriteFile(bad, []byte("not gzip"), 0600)
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: dir, Backup: bad}, seams, &c.Env); err == nil {
		t.Fatal("a broken backup restored")
	}
	unchanged("broken backup")

	// A backup bigger than any release still restores: the release cap is not the backup's.
	oldCap := releases.MaxExtractedBytes
	releases.MaxExtractedBytes = 4
	t.Cleanup(func() { releases.MaxExtractedBytes = oldCap })
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: dir}, seams, &c.Env); err != nil {
		t.Fatalf("recover: %v", err)
	}
	// Only the backup's files are left: nothing written after it survives beside them.
	if data, _ := os.ReadFile(filepath.Join(dir, "meow.db")); string(data) != "sqlite" {
		t.Fatalf("db after recover: %q", data)
	}
	for _, gone := range []string{wal, newer} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s survived the restore: %v", gone, err)
		}
	}
	if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+".*")); len(leftovers) > 0 {
		t.Fatalf("the restore left folders behind: %v", leftovers)
	}
}

func TestRecoverNeverTouchesAFolderThatIsNotWalkieState(t *testing.T) {
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	state, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}, seams, &c.Env)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// A wrong --dir must be refused, never swapped out and deleted.
	docs := filepath.Join(t.TempDir(), "Documents")
	os.MkdirAll(docs, 0700)
	thesis := filepath.Join(docs, "thesis.txt")
	os.WriteFile(thesis, []byte("years of work"), 0600)
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: docs, Backup: state.Backup}, seams, &c.Env); err == nil {
		t.Fatal("recover into a folder that is not walkie state was allowed")
	}
	if data, _ := os.ReadFile(thesis); string(data) != "years of work" {
		t.Fatalf("a refused recover touched the folder: %q", data)
	}
	// A file named as the folder is not state either.
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: thesis, Backup: state.Backup}, seams, &c.Env); err == nil {
		t.Fatal("recover over a plain file was allowed")
	}
	if data, _ := os.ReadFile(thesis); string(data) != "years of work" {
		t.Fatalf("a refused recover touched the file: %q", data)
	}
	// A state folder that is not there yet is a plain restore.
	fresh := filepath.Join(t.TempDir(), "state")
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: fresh, Backup: state.Backup}, seams, &c.Env); err != nil {
		t.Fatalf("recover into a missing folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fresh, "self")); err != nil {
		t.Fatalf("the missing folder was not restored: %v", err)
	}
	// A backup inside the state folder goes with the swap, even when the folder is a link.
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(dir, "kept.tar.gz")
	data, _ := os.ReadFile(state.Backup)
	os.WriteFile(inner, data, 0600)
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: link, Backup: inner}, seams, &c.Env); err == nil || !strings.Contains(err.Error(), "inside") {
		t.Fatalf("backup inside a linked state folder: %v", err)
	}
	if _, err := os.Stat(inner); err != nil {
		t.Fatalf("the backup was lost: %v", err)
	}
	os.Remove(inner)
}

func TestRecoverSaysWhereTheStateIsWhenTheSwapFails(t *testing.T) {
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}, seams, &c.Env); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	oldRename, oldRemove := upkeep.RenameDir, upkeep.RemoveDir
	t.Cleanup(func() { upkeep.RenameDir, upkeep.RemoveDir = oldRename, oldRemove })

	// The new folder cannot move in, and the live one cannot move back: the error must say
	// where the live state now sits, or the user cannot find it.
	calls := 0
	upkeep.RenameDir = func(from, to string) error {
		calls++
		if calls == 1 {
			return os.Rename(from, to)
		}
		return errors.New("disk said no")
	}
	_, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: dir}, seams, &c.Env)
	if err == nil || !strings.Contains(err.Error(), ".old") {
		t.Fatalf("a failed put-back did not say where the state is: %v", err)
	}
	// Put it back by hand for the next case.
	olds, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+".restore-*.old"))
	if len(olds) != 1 {
		t.Fatalf("live state not found beside the folder: %v", olds)
	}
	upkeep.RenameDir = os.Rename
	if err := os.Rename(olds[0], dir); err != nil {
		t.Fatal(err)
	}
	stale, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+".restore-*"))
	for _, s := range stale {
		os.RemoveAll(s)
	}

	// A swap that worked is a restore that worked, even when the old copy cannot be removed.
	upkeep.RemoveDir = func(string) error { return errors.New("busy") }
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: dir}, seams, &c.Env); err != nil {
		t.Fatalf("a done restore was reported as failed: %v", err)
	}
	upkeep.RemoveDir = os.RemoveAll
	stale, _ = filepath.Glob(filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+".restore-*"))
	for _, s := range stale {
		os.RemoveAll(s)
	}
}

// migratedState is an old installation after a migration, ready to be restored.
func migratedState(t *testing.T) (dir, backup string) {
	t.Helper()
	dir = legacyState(t)
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}, seams, &clienv.Env{Dir: dir}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	state, err := upkeep.ReadMigrationState(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, state.Backup
}

// restoreFolders lists the folders a restore leaves beside the state folder.
func restoreFolders(dir string) []string {
	found, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+".restore-*"))
	return found
}

func TestRestoreNamesAndKeepsWhatItLeavesBehind(t *testing.T) {
	oldRename, oldRemove := upkeep.RenameDir, upkeep.RemoveDir
	t.Cleanup(func() { upkeep.RenameDir, upkeep.RemoveDir = oldRename, oldRemove })

	// The swap worked but the old copy will not go: the restore stands, and the old copy
	// is handed back by name, still holding the state it replaced.
	dir, backup := migratedState(t)
	os.WriteFile(filepath.Join(dir, "meow.db"), []byte("changed"), 0600)
	upkeep.RemoveDir = func(string) error { return errors.New("busy") }
	leftover, err := upkeep.RestoreBackup(backup, dir)
	upkeep.RemoveDir = oldRemove
	if err != nil {
		t.Fatalf("a done restore was reported as failed: %v", err)
	}
	if !strings.HasSuffix(leftover, ".old") {
		t.Fatalf("the old copy was not named: %q", leftover)
	}
	if data, _ := os.ReadFile(filepath.Join(leftover, "meow.db")); string(data) != "changed" {
		t.Fatalf("the named folder does not hold the old state: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "meow.db")); string(data) != "sqlite" {
		t.Fatalf("the restore did not stand: %q", data)
	}

	// Both moves fail: both folders stay where they are, and the error names both.
	dir, backup = migratedState(t)
	os.WriteFile(filepath.Join(dir, "meow.db"), []byte("changed"), 0600)
	calls := 0
	upkeep.RenameDir = func(from, to string) error {
		calls++
		if calls == 1 {
			return os.Rename(from, to)
		}
		return errors.New("disk said no")
	}
	leftover, err = upkeep.RestoreBackup(backup, dir)
	upkeep.RenameDir = oldRename
	if err == nil || leftover != "" {
		t.Fatalf("a failed swap was not an error: %q, %v", leftover, err)
	}
	var fresh, parked string
	for _, found := range restoreFolders(dir) {
		if strings.HasSuffix(found, ".old") {
			parked = found
		} else {
			fresh = found
		}
	}
	if fresh == "" || parked == "" {
		t.Fatalf("the unpacked folder and its .old partner must both stay: %v", restoreFolders(dir))
	}
	// The old copy's name holds the unpacked folder's name, so each is checked as the phrase
	// that names it, not as a bare piece of text.
	if !strings.Contains(err.Error(), "the live state is in "+parked+" and") || !strings.HasSuffix(err.Error(), "the unpacked backup is in "+fresh) {
		t.Fatalf("the error does not name each folder on its own: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(parked, "meow.db")); string(data) != "changed" {
		t.Fatalf("the .old folder does not hold the live state: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(fresh, "meow.db")); string(data) != "sqlite" {
		t.Fatalf("the unpacked folder does not hold the backup: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(fresh, "self")); string(data) != "62800000001\n" {
		t.Fatalf("the unpacked folder lacks the backup's account file: %q", data)
	}

	// A swap that worked and a cleanup that worked leave nothing to warn about.
	dir, backup = migratedState(t)
	leftover, err = upkeep.RestoreBackup(backup, dir)
	if err != nil || leftover != "" {
		t.Fatalf("a clean restore left %q: %v", leftover, err)
	}
	if found := restoreFolders(dir); len(found) > 0 {
		t.Fatalf("a clean restore left folders behind: %v", found)
	}
}

func TestRecoverCommandWarnsAboutTheOldCopyAndStillSucceeds(t *testing.T) {
	dir, _ := migratedState(t)
	oldRemove := upkeep.RemoveDir
	t.Cleanup(func() { upkeep.RemoveDir = oldRemove })
	upkeep.RemoveDir = func(string) error { return errors.New("busy") }

	var out, errOut bytes.Buffer
	c := &cli{Env: clienv.Env{Dir: dir, Out: &out, Err: &errOut}}
	if code := upkeep.RecoverCommand(&c.Env, nil); code != 0 {
		t.Fatalf("exit code %d, stderr %q", code, errOut.String())
	}
	found := restoreFolders(dir)
	if len(found) != 1 || !strings.Contains(errOut.String(), found[0]) {
		t.Fatalf("the warning does not name the kept folder %v: %q", found, errOut.String())
	}
	if !strings.Contains(out.String(), "restored from") {
		t.Fatalf("the restore was not reported: %q", out.String())
	}
}

func TestMigrationCreatesABackupFolderThatIsNotThereYet(t *testing.T) {
	dir := legacyState(t)
	backups := filepath.Join(t.TempDir(), "walkie-backups", "new")
	// The real free-space reader, so a folder that does not exist yet is what it reads.
	seams := upkeep.MigrationSeams{Now: time.Now, FreeSpace: upkeep.FreeSpaceAt, DaemonRunning: func(string) bool { return false }}
	state, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: backups}, seams, &clienv.Env{Dir: dir})
	if err != nil {
		t.Fatalf("migrate into a new backup folder: %v", err)
	}
	// The record names the real folder, so the temp folder's own link is resolved too.
	realBackups, err := filepath.EvalSymlinks(backups)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(state.Backup) != realBackups {
		t.Fatalf("backup at %s, want it in %s", state.Backup, realBackups)
	}
	// Too little room is still a refusal.
	seams.FreeSpace = func(string) (int64, error) { return 1, nil }
	if _, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: filepath.Join(t.TempDir(), "other")}, seams, &clienv.Env{Dir: dir}); err == nil || !strings.Contains(err.Error(), "bytes free") {
		t.Fatalf("no room: %v", err)
	}
}

// chdirAs moves into dir and makes the shell-style working folder name the path as given,
// so a linked folder keeps its link name, the way a user's shell reports it.
func chdirAs(t *testing.T, dir string) {
	t.Helper()
	t.Chdir(dir)
	t.Setenv("PWD", dir)
}

func TestInsideComparesRealPaths(t *testing.T) {
	state := t.TempDir()
	// The state folder is reached through a link, as a home folder on a link would be.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(state, link); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	// A working folder that is a link to a folder under the state folder: its real parent
	// is the state folder, but its parent as text is the folder that holds the link.
	if err := os.Mkdir(filepath.Join(state, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "kept.tar.gz"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	subLink := filepath.Join(t.TempDir(), "sublink")
	if err := os.Symlink(filepath.Join(state, "sub"), subLink); err != nil {
		t.Fatal(err)
	}

	t.Run("dot-dot from a linked working folder", func(t *testing.T) {
		chdirAs(t, subLink)
		for _, p := range []string{"../kept.tar.gz", "../bk", "../bk/deeper", "..", ".", "../sub/../kept.tar.gz"} {
			if !upkeep.Inside(state, p) {
				t.Fatalf("%s reaches the state folder but was judged outside", p)
			}
		}
		if upkeep.Inside(filepath.Join(state, "sub"), "../kept.tar.gz") {
			t.Fatal("a file beside the folder was judged inside it")
		}
		if upkeep.Inside(state, "../../elsewhere") {
			t.Fatal("a path above the state folder was judged inside it")
		}
	})
	t.Run("dot-dot after a link in an absolute path", func(t *testing.T) {
		// Joined by hand: filepath.Join would clean the dot-dot away as text.
		for _, p := range []string{subLink + "/../kept.tar.gz", subLink + "/../bk/deeper"} {
			if !upkeep.Inside(state, p) {
				t.Fatalf("%s reaches the state folder but was judged outside", p)
			}
		}
	})
	t.Run("different letter case", func(t *testing.T) {
		base := t.TempDir()
		lower := filepath.Join(base, "walkie")
		if err := os.Mkdir(lower, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(lower, "kept.tar.gz"), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		upper := filepath.Join(base, "WALKIE")
		if _, err := os.Stat(upper); err != nil {
			t.Skip("this disk tells letter case apart")
		}
		for _, p := range []string{filepath.Join(upper, "kept.tar.gz"), filepath.Join(upper, "bk", "deeper"), upper} {
			if !upkeep.Inside(lower, p) {
				t.Fatalf("%s is the state folder under another letter case but was judged outside", p)
			}
		}
	})
	t.Run("link to a file inside the state folder", func(t *testing.T) {
		alias := filepath.Join(t.TempDir(), "alias.tar.gz")
		if err := os.Symlink(filepath.Join(state, "kept.tar.gz"), alias); err != nil {
			t.Fatal(err)
		}
		if !upkeep.Inside(state, alias) {
			t.Fatal("a link to a file inside the state folder was judged outside")
		}
	})
	t.Run("state folder that does not exist", func(t *testing.T) {
		gone := filepath.Join(outside, "gone")
		if upkeep.Inside(gone, filepath.Join(gone, "kept.tar.gz")) {
			t.Fatal("nothing can be inside a folder that is not there")
		}
	})
	t.Run("relative path from a linked working folder", func(t *testing.T) {
		chdirAs(t, link)
		if !upkeep.Inside(state, "kept.tar.gz") {
			t.Fatal("a relative path under a linked working folder was judged outside")
		}
	})
	t.Run("path through a linked parent", func(t *testing.T) {
		if !upkeep.Inside(state, filepath.Join(link, "sub", "kept.tar.gz")) {
			t.Fatal("a path through a link to the state folder was judged outside")
		}
		if !upkeep.Inside(link, filepath.Join(state, "kept.tar.gz")) {
			t.Fatal("a linked state folder did not hold a real path under it")
		}
	})
	t.Run("target that does not exist yet under a linked parent", func(t *testing.T) {
		if !upkeep.Inside(state, filepath.Join(link, "new", "deeper", "backups")) {
			t.Fatal("a folder not made yet under a linked parent was judged outside")
		}
	})
	t.Run("missing part that climbs back with dot-dot", func(t *testing.T) {
		// The state folder has a link beside it. A folder that is not there cannot be a link,
		// but a dot-dot after it climbs out, and the system follows it when the folder is made.
		base := t.TempDir()
		home := filepath.Join(base, "state")
		if err := os.Mkdir(home, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(home, filepath.Join(base, "link-to-state")); err != nil {
			t.Fatal(err)
		}
		chdirAs(t, base)
		sep := string(os.PathSeparator)
		for _, p := range []string{
			"missing" + sep + ".." + sep + "state" + sep + "bk",
			"missing" + sep + "new" + sep + ".." + sep + ".." + sep + "state" + sep + "bk",
			"missing" + sep + ".." + sep + "link-to-state" + sep + "bk",
			base + sep + "missing" + sep + ".." + sep + "state" + sep + "bk",
			"missing" + sep + ".." + sep + ".." + sep + "elsewhere",
			"missing" + sep + "..",
		} {
			if !upkeep.Inside(home, p) {
				t.Fatalf("%s climbs out of a missing folder but was judged outside", p)
			}
		}
		for _, p := range []string{
			"plain" + sep + "names" + sep + "bk",
			"missing" + sep + "." + sep + "new" + sep + "bk",
			"." + sep + "missing" + sep + "bk",
			base + sep + "missing" + sep + "." + sep + "bk",
		} {
			if upkeep.Inside(home, p) {
				t.Fatalf("%s is a missing tail with no dot-dot outside the state folder but was judged inside", p)
			}
		}
	})
	t.Run("link loop", func(t *testing.T) {
		loops := t.TempDir()
		a, b := filepath.Join(loops, "a"), filepath.Join(loops, "b")
		if err := os.Symlink(b, a); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(a, b); err != nil {
			t.Fatal(err)
		}
		if !upkeep.Inside(state, filepath.Join(a, "kept.tar.gz")) {
			t.Fatal("a path that cannot be resolved was judged outside")
		}
	})
	t.Run("parent folder that cannot be read", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads any folder")
		}
		locked := filepath.Join(t.TempDir(), "locked")
		if err := os.Mkdir(locked, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(locked, 0000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(locked, 0700) })
		if !upkeep.Inside(state, filepath.Join(locked, "backups")) {
			t.Fatal("a path under a folder that cannot be read was judged outside")
		}
	})
	t.Run("outside paths stay outside", func(t *testing.T) {
		chdirAs(t, outside)
		for _, p := range []string{
			filepath.Join(outside, "kept.tar.gz"),
			"kept.tar.gz",
			filepath.Join(outside, "not", "made", "yet"),
			filepath.Dir(state),
		} {
			if upkeep.Inside(state, p) {
				t.Fatalf("%s was judged inside the state folder", p)
			}
		}
	})
}

func TestRecoverRefusesARelativeBackupInsideAStateFolderReachedByALink(t *testing.T) {
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	state, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}, seams, &c.Env)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	inner := filepath.Join(dir, "kept.tar.gz")
	data, _ := os.ReadFile(state.Backup)
	if err := os.WriteFile(inner, data, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	chdirAs(t, link)
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: link, Backup: "kept.tar.gz"}, seams, &c.Env); err == nil || !strings.Contains(err.Error(), "inside") {
		t.Fatalf("a relative backup inside the linked state folder: %v", err)
	}
	if _, err := os.Stat(inner); err != nil {
		t.Fatalf("the backup was deleted by a refused recover: %v", err)
	}
}

func TestMigrationRefusesARelativeBackupFolderInsideTheStateFolderThroughALink(t *testing.T) {
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	chdirAs(t, link)
	_, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: "backups"}, seams, &c.Env)
	if err == nil || !errors.Is(err, upkeep.ErrMigrationRefused) || !strings.Contains(err.Error(), "inside") {
		t.Fatalf("a backup folder inside the state folder through a link: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "backups")); !os.IsNotExist(err) {
		t.Fatalf("a refused migration made the backup folder: %v", err)
	}
}

func TestRecoverRefusesADotDotBackupInsideTheStateFolderFromALinkedWorkingFolder(t *testing.T) {
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	state, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}, seams, &c.Env)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	inner := filepath.Join(dir, "kept.tar.gz")
	data, _ := os.ReadFile(state.Backup)
	if err := os.WriteFile(inner, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	// The working folder is a link to a folder under the state folder, so ../ means the
	// state folder itself, though the link's own parent is somewhere else.
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(filepath.Join(dir, "sub"), link); err != nil {
		t.Fatal(err)
	}
	chdirAs(t, link)
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: dir, Backup: "../kept.tar.gz"}, seams, &c.Env); err == nil || !errors.Is(err, upkeep.ErrMigrationRefused) || !strings.Contains(err.Error(), "inside") {
		t.Fatalf("a ../ backup inside the state folder: %v", err)
	}
	if _, err := os.Stat(inner); err != nil {
		t.Fatalf("the backup was deleted by a refused recover: %v", err)
	}
}

func TestMigrationRefusesADotDotBackupFolderInsideTheStateFolderFromALinkedWorkingFolder(t *testing.T) {
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(filepath.Join(dir, "sub"), link); err != nil {
		t.Fatal(err)
	}
	chdirAs(t, link)
	_, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: "../bk"}, seams, &c.Env)
	if err == nil || !errors.Is(err, upkeep.ErrMigrationRefused) || !strings.Contains(err.Error(), "inside") {
		t.Fatalf("a ../ backup folder inside the state folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bk")); !os.IsNotExist(err) {
		t.Fatalf("a refused migration made the backup folder: %v", err)
	}
}

func TestMigrationWritesTheArchiveWhereTheFolderWasJudged(t *testing.T) {
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	// The working folder is a plain folder; its link sibling points far away. The folder
	// "away/../bk" means the one beside the link's real target, not the one beside the
	// link, so the archive has to go there and nowhere else.
	base := t.TempDir()
	work := filepath.Join(base, "work")
	target := filepath.Join(base, "far", "target")
	if err := os.MkdirAll(work, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(work, "away")); err != nil {
		t.Fatal(err)
	}
	chdirAs(t, work)
	state, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: "away/../bk"}, seams, &c.Env)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	want := filepath.Join(base, "far", "bk")
	if _, err := os.Stat(filepath.Join(want, filepath.Base(state.Backup))); err != nil {
		t.Fatalf("archive %s is not in the folder %s: %v", state.Backup, want, err)
	}
	if _, err := os.Stat(filepath.Join(work, "bk")); !os.IsNotExist(err) {
		t.Fatalf("the archive folder was also made beside the working folder: %v", err)
	}
}

// linkedMigration lays out an old state folder and a working folder reached through a link,
// and moves into it. From the link, ../ means the folder above the real working folder.
func linkedMigration(t *testing.T) (top, old string, c *cli) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	top = filepath.Join(base, "top")
	old = filepath.Join(top, "old")
	if err := os.MkdirAll(filepath.Join(top, "work"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(legacyState(t), old); err != nil {
		t.Fatal(err)
	}
	hop := filepath.Join(base, "hop")
	if err := os.Symlink(filepath.Join(top, "work"), hop); err != nil {
		t.Fatal(err)
	}
	chdirAs(t, hop)
	return top, old, &cli{Env: clienv.Env{Dir: old}}
}

func TestMigrationRecordsRealPathsThatWorkFromAnyFolder(t *testing.T) {
	top, old, c := linkedMigration(t)
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	state, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: "../old", To: old, BackupDir: "../bk"}, seams, &c.Env)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	recorded, err := upkeep.ReadMigrationState(old)
	if err != nil {
		t.Fatal(err)
	}
	// What is returned, and so printed, is what the record holds.
	if recorded.Backup != state.Backup || recorded.From != state.From {
		t.Fatalf("returned %+v, recorded %+v", state, recorded)
	}
	wantBackup := filepath.Join(top, "bk", filepath.Base(recorded.Backup))
	for name, got := range map[string][2]string{
		"backup": {recorded.Backup, wantBackup},
		"from":   {recorded.From, old},
	} {
		if got[0] != got[1] {
			t.Fatalf("%s recorded as %q, want %q", name, got[0], got[1])
		}
		if strings.Contains(got[0], "..") || strings.Contains(got[0], "//") {
			t.Fatalf("%s %q still has a .. part or a double separator", name, got[0])
		}
		if resolved, err := filepath.EvalSymlinks(got[0]); err != nil || resolved != got[0] {
			t.Fatalf("%s %q goes through a link: %q %v", name, got[0], resolved, err)
		}
	}
	// A plain recover from a folder that has nothing to do with the migration still finds
	// the archive.
	chdirAs(t, t.TempDir())
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: old}, seams, &c.Env); err != nil {
		t.Fatalf("recover from another folder: %v", err)
	}
}

func TestMigrationLeavesNothingWhenARealPathCannotBeFound(t *testing.T) {
	_, old, c := linkedMigration(t)
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	backups := t.TempDir()
	saved := upkeep.ResolvedPath
	t.Cleanup(func() { upkeep.ResolvedPath = saved })
	upkeep.ResolvedPath = func(path string) (string, error) { return "", errors.New("gone") }
	_, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: old, To: old, BackupDir: backups}, seams, &c.Env)
	if err == nil || !strings.Contains(err.Error(), backups) {
		t.Fatalf("the error must name the path it could not resolve: %v", err)
	}
	if left, _ := os.ReadDir(backups); len(left) != 0 {
		t.Fatalf("a failed migration left files in the backup folder: %v", left)
	}
	if _, err := os.Stat(filepath.Join(old, upkeep.ActivationFile)); !os.IsNotExist(err) {
		t.Fatalf("a failed migration wrote its record: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(old, "meow.db")); string(data) != "sqlite" {
		t.Fatalf("a failed migration touched the old folder: %q", data)
	}
	// The old folder's real path can fail too, after the archive's was found.
	upkeep.ResolvedPath = func(path string) (string, error) {
		if path == "../old" {
			return "", errors.New("gone")
		}
		return saved(path)
	}
	_, err = upkeep.MigrateWith(upkeep.MigrateOptions{From: "../old", To: old, BackupDir: backups}, seams, &c.Env)
	if err == nil || !strings.Contains(err.Error(), "../old") {
		t.Fatalf("the error must name the old folder it could not resolve: %v", err)
	}
	if left, _ := os.ReadDir(backups); len(left) != 0 {
		t.Fatalf("a failed migration left files in the backup folder: %v", left)
	}
	if _, err := os.Stat(filepath.Join(old, upkeep.ActivationFile)); !os.IsNotExist(err) {
		t.Fatalf("a failed migration wrote its record: %v", err)
	}
}

func TestMigrationRefusesABackupFolderWhoseMissingPartClimbsBackIntoTheStateFolder(t *testing.T) {
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	parent := filepath.Dir(dir)
	chdirAs(t, parent)
	_, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: "typo/../" + filepath.Base(dir) + "/bk"}, seams, &c.Env)
	if err == nil || !errors.Is(err, upkeep.ErrMigrationRefused) || !strings.Contains(err.Error(), "inside the state folder") {
		t.Fatalf("a backup folder that climbs back into the state folder: %v", err)
	}
	// Nothing is made before the refusal, or the system would follow the dot-dot into the state folder.
	if _, err := os.Stat(filepath.Join(parent, "typo")); !os.IsNotExist(err) {
		t.Fatalf("a refused migration made the missing folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bk")); !os.IsNotExist(err) {
		t.Fatalf("a refused migration made a folder inside the state folder: %v", err)
	}
}

func TestRecoverRefusesARecordOnlyOrBrokenRecordFolder(t *testing.T) {
	old := legacyState(t)
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	// The migration came from another folder, so the new folder holds only the record.
	fresh := filepath.Join(t.TempDir(), "new")
	os.MkdirAll(fresh, 0700)
	c := &cli{Env: clienv.Env{Dir: fresh}}
	state, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: old, To: fresh, BackupDir: t.TempDir()}, seams, &c.Env)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// Restoring here would put the old account keys in two folders: refuse, and say the
	// old folder is untouched and still usable.
	_, _, err = upkeep.RecoverWith(upkeep.RecoverOptions{Dir: fresh}, seams, &c.Env)
	if err == nil || !strings.Contains(err.Error(), old) || !strings.Contains(err.Error(), "never changed") {
		t.Fatalf("record-only folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fresh, "self")); !os.IsNotExist(err) {
		t.Fatalf("a refused recover restored the account: %v", err)
	}

	// A record that is not valid stops recover, with or without --backup, and its own
	// message wins over the owner check.
	for _, body := range []string{"{not json", "{}", `{"v":2,"backup":"b.tar.gz"}`, `{"v":1}`} {
		for _, withSelf := range []bool{true, false} {
			dir := t.TempDir()
			if withSelf {
				os.WriteFile(filepath.Join(dir, "self"), []byte("62800000001\n"), 0600)
			}
			os.WriteFile(filepath.Join(dir, "meow.db"), []byte("live"), 0600)
			record := filepath.Join(dir, upkeep.ActivationFile)
			os.WriteFile(record, []byte(body), 0600)
			for _, backup := range []string{"", state.Backup} {
				_, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: dir, Backup: backup}, seams, &clienv.Env{Dir: dir})
				if err == nil || !strings.Contains(err.Error(), record) || !strings.Contains(err.Error(), "remove") {
					t.Fatalf("record %q self %v backup %q: %v", body, withSelf, backup, err)
				}
				if data, _ := os.ReadFile(filepath.Join(dir, "meow.db")); string(data) != "live" {
					t.Fatalf("record %q: the live state was replaced", body)
				}
			}
		}
	}
}

func TestRecoverIgnoresATrailingSlash(t *testing.T) {
	dir := legacyState(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	seams := upkeep.MigrationSeams{
		Now:           time.Now,
		FreeSpace:     func(string) (int64, error) { return 1 << 30, nil },
		DaemonRunning: func(string) bool { return false },
	}
	state, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: dir, To: dir, BackupDir: t.TempDir()}, seams, &c.Env)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// A missing folder named with a slash, as tab completion writes it, restores.
	missing := filepath.Join(t.TempDir(), "state")
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: missing + "/", Backup: state.Backup}, seams, &c.Env); err != nil {
		t.Fatalf("missing folder with a slash: %v", err)
	}
	if _, err := os.Stat(filepath.Join(missing, "self")); err != nil {
		t.Fatalf("the folder was not restored: %v", err)
	}
	// A failure leaves nothing behind.
	bad := filepath.Join(t.TempDir(), "bad.tar.gz")
	os.WriteFile(bad, []byte("not gzip"), 0600)
	gone := filepath.Join(t.TempDir(), "gone")
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: gone + "/", Backup: bad}, seams, &c.Env); err == nil {
		t.Fatal("a broken backup restored")
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Fatalf("a failed recover left a folder: %v", err)
	}
	// An existing state folder with a slash restores as without it.
	if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: dir + "/"}, seams, &c.Env); err != nil {
		t.Fatalf("state folder with a slash: %v", err)
	}
}

func TestACutRestoreIsFinishedBeforeANewStateFolder(t *testing.T) {
	// cutRestore lays out what a crash between the two restore renames leaves beside dir.
	cutRestore := func(t *testing.T, dir, suffix string) (restored, old string) {
		t.Helper()
		parent, base := filepath.Dir(dir), filepath.Base(dir)
		restored = filepath.Join(parent, "."+base+".restore-"+suffix)
		old = restored + ".old"
		for _, d := range []string{restored, old} {
			os.MkdirAll(d, 0700)
		}
		os.WriteFile(filepath.Join(restored, "self"), []byte("from the backup\n"), 0600)
		os.WriteFile(filepath.Join(old, "self"), []byte("from before\n"), 0600)
		return restored, old
	}
	state := func(t *testing.T) string { return filepath.Join(t.TempDir(), "state") }

	// A pair: the restore is finished, the old copy stays and is named.
	dir := state(t)
	_, old := cutRestore(t, dir, "111")
	note, err := upkeep.FinishCutRestore(dir)
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "self")); string(data) != "from the backup\n" {
		t.Fatalf("pair: state holds %q, want the restored backup", data)
	}
	if _, err := os.Stat(old); err != nil || !strings.Contains(note, old) {
		t.Fatalf("pair: the old copy must stay and be named: %v %q", err, note)
	}

	// A lone old copy: the user may have removed the state on purpose, so nothing moves.
	dir = state(t)
	restored, old := cutRestore(t, dir, "222")
	os.RemoveAll(restored)
	note, err = upkeep.FinishCutRestore(dir)
	if err != nil {
		t.Fatalf("lone old: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("lone old: a state folder appeared: %v", err)
	}
	if !strings.Contains(note, old) {
		t.Fatalf("lone old: its path was not named: %q", note)
	}

	// Two pairs: nothing can tell which one the user meant, so stop and name them.
	dir = state(t)
	r1, _ := cutRestore(t, dir, "333")
	r2, _ := cutRestore(t, dir, "444")
	if _, err := upkeep.FinishCutRestore(dir); err == nil || !strings.Contains(err.Error(), r1) || !strings.Contains(err.Error(), r2) {
		t.Fatalf("two pairs: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("two pairs: something moved: %v", err)
	}

	// A state folder that exists is never replaced, and unrelated dot folders are ignored.
	dir = state(t)
	os.MkdirAll(dir, 0700)
	os.WriteFile(filepath.Join(dir, "self"), []byte("live\n"), 0600)
	cutRestore(t, dir, "555")
	os.MkdirAll(filepath.Join(filepath.Dir(dir), ".other"), 0700)
	if note, err := upkeep.FinishCutRestore(dir); err != nil || note != "" {
		t.Fatalf("existing folder: %q %v", note, err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "self")); string(data) != "live\n" {
		t.Fatalf("existing folder was replaced: %q", data)
	}

	// Through the command: a pair is finished before the command runs, and two pairs stop it.
	dir = state(t)
	cutRestore(t, dir, "666")
	code, _, errOut := runTestCLI(t, dir, "sleep", "status")
	if code != 0 || !strings.Contains(errOut, "restore") {
		t.Fatalf("command with a pair: exit %d err %q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "self")); err != nil {
		t.Fatalf("the command made a fresh state folder instead: %v", err)
	}
	dir = state(t)
	cutRestore(t, dir, "777")
	cutRestore(t, dir, "888")
	if code, _, _ := runTestCLI(t, dir, "sleep", "status"); code == 0 {
		t.Fatal("a command ran past two cut restores")
	}
}

func TestRecoverFinishesACutRestoreAndSaysAFileIsNoFolder(t *testing.T) {
	seams := upkeep.MigrationSeams{Now: time.Now, FreeSpace: func(string) (int64, error) { return 1 << 30, nil }, DaemonRunning: func(string) bool { return false }}
	// Recover itself finishes a cut restore first, and says so.
	dir := filepath.Join(t.TempDir(), "state")
	restored := filepath.Join(filepath.Dir(dir), ".state.restore-1")
	for _, d := range []string{restored, restored + ".old"} {
		os.MkdirAll(d, 0700)
		os.WriteFile(filepath.Join(d, "self"), []byte("62800000001\n"), 0600)
	}
	var shown strings.Builder
	upkeep.RecoverWith(upkeep.RecoverOptions{Dir: dir}, seams, &clienv.Env{Dir: dir, Err: &shown})
	if _, err := os.Stat(filepath.Join(dir, "self")); err != nil || !strings.Contains(shown.String(), "cut short") {
		t.Fatalf("recover did not finish the cut restore: %v %q", err, shown.String())
	}
}

func TestRecoverRefusesARecordItCannotRead(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a file of mode 000")
	}
	seams := upkeep.MigrationSeams{Now: time.Now, FreeSpace: func(string) (int64, error) { return 1 << 30, nil }, DaemonRunning: func(string) bool { return false }}
	src := legacyState(t)
	state, err := upkeep.MigrateWith(upkeep.MigrateOptions{From: src, To: src, BackupDir: t.TempDir()}, seams, &clienv.Env{Dir: src})
	if err != nil {
		t.Fatal(err)
	}
	// A record that is there but cannot be read may say activated: nothing may restore
	// over it, with or without --backup.
	for _, kind := range []string{"unreadable", "folder"} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "self"), []byte("62800000001\n"), 0600)
		os.WriteFile(filepath.Join(dir, "meow.db"), []byte("live"), 0600)
		record := filepath.Join(dir, upkeep.ActivationFile)
		if kind == "unreadable" {
			os.WriteFile(record, []byte(`{"v":1,"backup":"b.tar.gz","activated":true}`), 0000)
			t.Cleanup(func() { os.Chmod(record, 0600) })
		} else {
			os.MkdirAll(record, 0700)
		}
		for _, backup := range []string{"", state.Backup} {
			if _, _, err := upkeep.RecoverWith(upkeep.RecoverOptions{Dir: dir, Backup: backup}, seams, &clienv.Env{Dir: dir}); err == nil || !strings.Contains(err.Error(), upkeep.ActivationFile) {
				t.Fatalf("%s record, backup %q: %v", kind, backup, err)
			}
			if data, _ := os.ReadFile(filepath.Join(dir, "meow.db")); string(data) != "live" {
				t.Fatalf("%s record: the live state was replaced", kind)
			}
		}
	}
}
