package workspaces

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// gitRepo makes a throwaway repository with one commit, so a linked worktree can be added.
func gitRepo(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(dir, "seed.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "seed.txt")
	run("commit", "-q", "-m", "seed")
}

func TestProjectName(t *testing.T) {
	root := filepath.Join(t.TempDir(), "shop-api")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	gitRepo(t, root)

	t.Run("root", func(t *testing.T) {
		if got := ProjectIn(root); got != "shop-api" {
			t.Fatalf("root: %q, want shop-api", got)
		}
	})

	t.Run("subdirectory", func(t *testing.T) {
		sub := filepath.Join(root, "src", "deep")
		if err := os.MkdirAll(sub, 0700); err != nil {
			t.Fatal(err)
		}
		if got := ProjectIn(sub); got != "shop-api" {
			t.Fatalf("subdirectory: %q, want shop-api", got)
		}
	})

	t.Run("worktree", func(t *testing.T) {
		wt := filepath.Join(filepath.Dir(root), "feature-branch")
		cmd := exec.Command("git", "worktree", "add", wt, "-b", "feature")
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git worktree add: %v\n%s", err, out)
		}
		if got := ProjectIn(wt); got != "shop-api" {
			t.Fatalf("worktree: %q, want shop-api", got)
		}
	})

	t.Run("outside git", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "acme  web")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if got := ProjectIn(dir); got != "acme web" {
			t.Fatalf("outside git: %q, want acme web", got)
		}
	})

	t.Run("root of the file system", func(t *testing.T) {
		if got := ProjectIn("/"); got != "session" {
			t.Fatalf("root: %q, want session", got)
		}
	})

	t.Run("control character", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "bad\nname")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if got := ProjectIn(dir); got != "session" {
			t.Fatalf("control character: %q, want session", got)
		}
	})

	t.Run("empty", func(t *testing.T) {
		if got := CleanProject(""); got != "session" {
			t.Fatalf("empty: %q, want session", got)
		}
	})
}

// A subdirectory still names the main checkout, which is what makes it one project.
func TestMainRepoRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "shop-api")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	gitRepo(t, root)
	want, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "src")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	got, err := filepath.EvalSymlinks(MainRepoRoot(sub))
	if err != nil {
		t.Fatalf("MainRepoRoot: %v", err)
	}
	if got != want {
		t.Fatalf("MainRepoRoot = %q, want %q", got, want)
	}
	if outside := MainRepoRoot(t.TempDir()); outside != "" {
		t.Fatalf("MainRepoRoot outside Git = %q, want empty", outside)
	}
}

// A side question reads the code where it is built, so every other checkout of the repo counts,
// and a folder that is gone does not.
func TestWorktrees(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, kept, deleted := filepath.Join(base, "shop"), filepath.Join(base, "kept tree"), filepath.Join(base, "deleted")
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	gitRepo(t, root)
	if got := Worktrees(t.Context(), root); len(got) != 0 {
		t.Fatalf("a repo with one checkout: %q, want none", got)
	}
	for branch, dir := range map[string]string{"kept": kept, "deleted": deleted} {
		if out, err := exec.Command("git", "-C", root, "worktree", "add", dir, "-b", branch).CombinedOutput(); err != nil {
			t.Fatalf("git worktree add: %v\n%s", err, out)
		}
	}
	if err := os.RemoveAll(deleted); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		dir  string
		want []string
	}{
		"from the main checkout": {root, []string{kept}},
		"from a subfolder":       {filepath.Join(root, "src"), []string{kept}},
		"from a linked worktree": {kept, []string{root}},
		"outside Git":            {t.TempDir(), nil},
	} {
		if got := Worktrees(t.Context(), c.dir); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}

	// A folder on a disk that went away can hold git for good. The caller's time limit must end it.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nexec /bin/sleep 20\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if got := Worktrees(ctx, root); got != nil || time.Since(start) > 10*time.Second {
		t.Errorf("a git that hangs: %q after %s", got, time.Since(start))
	}
}
