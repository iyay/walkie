package cmdline

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/statedir"
)

func TestShellSaysItsState(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WALKIE_STATE", dir)
	for _, want := range []string{"off\n", "on\n"} {
		if want == "on\n" {
			if err := statedir.WriteFile(filepath.Join(dir, "shell-on"), ""); err != nil {
				t.Fatal(err)
			}
		}
		var out, errOut bytes.Buffer
		if code := RunCLI(context.Background(), []string{"shell"}, strings.NewReader(""), &out, &errOut); code != 0 || out.String() != want {
			t.Fatalf("exit %d, it says %q, want %q; stderr %q", code, out.String(), want, errOut.String())
		}
	}
}
