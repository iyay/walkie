package clienv

import (
	"os"
	"path/filepath"
	"testing"
)

// ForgetAsked keeps every id it was not given, and a missing file or no ids is no error.
func TestForgetAskedDropsOnlyTheGivenIDs(t *testing.T) {
	c := &Env{Dir: t.TempDir()}
	path := filepath.Join(c.SessionDir(3), StopAskedFile)
	if err := ForgetAsked(c, 3, []string{"m-1"}); err != nil {
		t.Fatalf("no file: %v", err)
	}
	if err := os.MkdirAll(c.SessionDir(3), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, before, after string
		ids                 []string
	}{
		{"none of them", "m-1\nm-2\n", "m-1\nm-2\n", []string{"m-9"}},
		{"some of them", "m-1\nm-2\n", "m-2\n", []string{"m-1"}},
		{"all of them", "m-1\nm-2\n", "", []string{"m-1", "m-2"}},
	} {
		if err := os.WriteFile(path, []byte(tc.before), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := ForgetAsked(c, 3, tc.ids); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != tc.after {
			t.Fatalf("%s: file %q (%v), want %q", tc.name, got, err, tc.after)
		}
	}
	// A session folder that cannot be written keeps the file as it was and gives the error.
	if err := os.WriteFile(path, []byte("m-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(c.SessionDir(3), 0o500); err != nil {
		t.Fatal(err)
	}
	err := ForgetAsked(c, 3, []string{"m-1"})
	os.Chmod(c.SessionDir(3), 0o700)
	if got, _ := os.ReadFile(path); err == nil || string(got) != "m-1\n" {
		t.Fatalf("read-only folder: err %v, file %q; want an error and the file kept", err, got)
	}
	// A folder in its place cannot be read, so the error comes back.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ForgetAsked(c, 3, []string{"m-1"}); err == nil {
		t.Fatal("a folder in place of the file gave no error")
	}
}
