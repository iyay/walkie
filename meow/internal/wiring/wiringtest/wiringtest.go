// Package wiringtest holds test helpers that the wiring tests and the install tests of the
// program both need. A test cannot use a test file of another package, so they live in a
// package of their own. Only test files import it, so it is in no build of walkie.
package wiringtest

import (
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/releases"
)

// HarnessHome is a home with the given harness folders already there.
func HarnessHome(t *testing.T, dirs ...string) string {
	t.Helper()
	home := t.TempDir()
	for _, rel := range dirs {
		if err := os.MkdirAll(filepath.Join(home, rel), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// ReadTextOrEmpty reads a file, empty when it is missing.
func ReadTextOrEmpty(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

// WriteAsset puts one file of a release in a version folder of the temp home.
func WriteAsset(t *testing.T, home, version, rel, body string) {
	t.Helper()
	path := filepath.Join(releases.AppVersionsDir(home), version, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

// WriteSettings puts one settings file under home, making its folder first.
func WriteSettings(t *testing.T, home, rel, body string) {
	t.Helper()
	path := filepath.Join(home, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

// BlockRecordSave makes the record at recordPath impossible to save while everything beside
// it, the journal included, can still be written: its temp file's name is taken by a folder.
func BlockRecordSave(t *testing.T, recordPath string) (unblock func()) {
	t.Helper()
	tmp := recordPath + ".tmp"
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	unblock = func() { os.Remove(tmp) }
	t.Cleanup(unblock)
	return unblock
}
