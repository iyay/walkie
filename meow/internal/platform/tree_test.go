package platform

import "testing"

func TestProgramOfNamesTheProgramOfACommandLine(t *testing.T) {
	const versions = "/home/someone/.local/share/claude/versions/"
	for _, tc := range []struct {
		command, want string
	}{
		// A forked Claude Code conversation can run as the versioned file itself.
		{versions + "2.1.345 --session-id new-id --fork-session --resume old-id", "claude"},
		{versions + "2.1.339", "claude"},
		// The two folder names are read from the path as it is written.
		{"claude/versions/2.1.345", "claude"},
		{"versions/2.1.345", "2.1.345"},
		{"./2.1.345", "2.1.345"},
		// A file named like a version anywhere else is not Claude Code.
		{"/home/someone/bin/2.1.345", "2.1.345"},
		{"/home/someone/.local/share/claude/2.1.345", "2.1.345"},
		{"/home/someone/.local/share/claude/builds/2.1.345", "2.1.345"},
		{"/home/someone/.local/share/other/versions/2.1.345", "2.1.345"},
		// A name that is no version is not Claude Code either.
		{versions + "latest", "latest"},
		{versions + "2.1", "2.1"},
		{versions + "2.1.345-x", "2.1.345-x"},
		{versions, "versions"},
		// The process table joins the words with spaces, so a folder with a space splits.
		{"/home/some one/.local/share/claude/versions/2.1.345 --resume x", "some"},
		// Only the first word names the program, and node or bun never run this file.
		{"/usr/bin/env " + versions + "2.1.345", "env"},
		{"/bin/zsh -c " + versions + "2.1.345", "zsh"},
		{"node " + versions + "2.1.345", "2.1.345"},
		{"bun " + versions + "2.1.345", "2.1.345"},
		// Every other command line reads as it always did.
		{"", ""},
		{"   ", ""},
		{"claude", "claude"},
		{"/home/someone/.local/bin/claude --resume x", "claude"},
		{"node /usr/local/lib/node_modules/.bin/claude", "claude"},
		{"codex --yolo", "codex"},
		{"bun /opt/omp/bin/omp", "omp"},
		{"node /opt/pi/bin/pi", "pi"},
		{"bun", "bun"},
		{"/usr/local/bin/node", "node"},
		{"/home/someone/.opencode/bin/opencode.exe serve", "opencode"},
		{"opencode", "opencode"},
		{"-zsh", "-zsh"},
		{"/bin/zsh -c walkie start", "zsh"},
		{"/home/someone/.local/bin/walkie daemon /state", "walkie"},
		{"login -pfl someone /bin/bash", "login"},
	} {
		if got := ProgramOf(tc.command); got != tc.want {
			t.Errorf("ProgramOf(%q) = %q, want %q", tc.command, got, tc.want)
		}
	}
}
