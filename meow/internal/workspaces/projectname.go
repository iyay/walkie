package workspaces

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// FallbackProject names a session when no folder name can be used, like a start at /.
const FallbackProject = "session"

// ProjectIn is the project a session started in dir carries: the main repository's folder
// name, which comes out the same from a subdirectory and from a linked worktree. Outside Git
// it is dir's own name.
func ProjectIn(dir string) string {
	if name := mainRepoName(dir); name != "" {
		return CleanProject(name)
	}
	return CleanProject(filepath.Base(dir))
}

// ProjectName is ProjectIn for the folder this command runs in.
func ProjectName() string {
	dir, err := os.Getwd()
	if err != nil {
		return FallbackProject
	}
	return ProjectIn(dir)
}

// mainRepoName is the folder name of the main checkout, empty outside Git. The first worktree
// entry is the main checkout even when the caller stands in a linked worktree or a
// subdirectory, so a branch folder or the caller's own folder never becomes the project.
func mainRepoName(dir string) string {
	root := MainRepoRoot(dir)
	if root == "" {
		return ""
	}
	return filepath.Base(root)
}

// MainRepoRoot is the main checkout's folder path, empty outside Git. A linked worktree and a
// subdirectory both point back to it, which is what makes them one project.
func MainRepoRoot(dir string) string {
	out, err := exec.Command("git", "-C", dir, "worktree", "list", "--porcelain", "-z").Output()
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(string(out), "\x00")
	root, ok := strings.CutPrefix(first, "worktree ")
	if !ok {
		return ""
	}
	return strings.TrimSpace(root)
}

// CleanProject keeps one space between words and refuses a name that cannot travel in a pin,
// so a break or a control character never splits the pinned line. The raw name is checked
// before the words are collapsed, since collapsing would hide a break as a space.
func CleanProject(name string) string {
	if strings.ContainsFunc(name, func(r rune) bool {
		return r < 32 || r == 0x7f || r == '\u2028' || r == '\u2029'
	}) {
		return FallbackProject
	}
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || strings.Trim(name, string(filepath.Separator)) == "" || name == "." {
		return FallbackProject
	}
	return name
}

// BranchIn is the branch the started folder is on. Outside Git, or on a detached HEAD, there is
// no branch to name, so the pin says none.
func BranchIn(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		return "none"
	}
	name := strings.TrimSpace(string(out))
	if name == "" || name == "HEAD" {
		return "none"
	}
	return name
}
