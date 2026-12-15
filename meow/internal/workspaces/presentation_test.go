package workspaces

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBranchIn(t *testing.T) {
	if got := BranchIn(t.TempDir()); got != "none" {
		t.Fatalf("outside Git: %q, want none", got)
	}
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	gitRepo(t, repo)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	git("checkout", "-q", "-b", "trunk")
	if got := BranchIn(repo); got != "trunk" {
		t.Fatalf("branch of the repo: %q, want trunk", got)
	}
	git("checkout", "-q", "--detach")
	if got := BranchIn(repo); got != "none" {
		t.Fatalf("detached HEAD: %q, want none", got)
	}
}
