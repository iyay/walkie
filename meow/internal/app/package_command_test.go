package app

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/outbound"
	"walkie/internal/watching"
)

func TestHoldLargePackageUsesOneBoundedRealCommand(t *testing.T) {
	dir := codexTestSession(t)
	bin := t.TempDir()
	capture := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$WALKIE_TEST_CAPTURE\"\nexec /usr/bin/true \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("WALKIE_TEST_CAPTURE", capture)
	c := &cli{Env: clienv.Env{Dir: dir}}
	a := watching.AdapterFor(&c.Env, 1).(outbound.RerouteAdapter).Inner
	text := strings.Repeat("reference content\n", 100000)
	item := delivery.Routed{N: 1, Kind: "ORDER", ID: "package", Members: []delivery.Routed{{Kind: "REFERENCE", ID: "report", Forwarded: true}}}
	rec := delivery.Record{Session: 1, Source: "package", HarnessID: "thread-1", Text: text}
	for i := 0; i < 2; i++ {
		state, err := a.Admit(context.Background(), item, rec)
		if err != nil || state != delivery.AdmissionConfirmed {
			t.Fatalf("real command: %s %v", state, err)
		}
		raw, err := os.ReadFile(capture)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > delivery.MaxRecordBytes {
			t.Fatalf("command still carries large package: %d bytes", len(raw))
		}
		_, tail, ok := strings.Cut(string(raw), "Held package file: ")
		if !ok {
			t.Fatalf("no package path: %s", raw)
		}
		quoted, _, _ := strings.Cut(tail, ". Read the complete file")
		path, err := strconv.Unquote(quoted)
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(path)
		if err != nil || string(body) != text {
			t.Fatalf("package file incomplete: %d bytes %v", len(body), err)
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("package privacy: %v %v", info, err)
		}
	}
}

func TestHoldPackageFileFailureNeverCallsHarness(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	a := harnessrt.CommandAdapter{Dir: dir, Name: "Codex", Run: func(context.Context, ...string) (string, error) { calls++; return "", nil }}
	item := delivery.Routed{Kind: "ORDER", Members: []delivery.Routed{{ID: "report"}}}
	for _, rec := range []delivery.Record{{Session: 1, Source: "../escape"}, {Session: 0, Source: "package"}, {Session: 1, Source: "blocked"}} {
		rec.Text = strings.Repeat("x", delivery.MaxRecordBytes+1)
		if rec.Source == "blocked" {
			if err := os.MkdirAll(filepath.Join(dir, "sessions", "1", "packages", "blocked.txt"), 0700); err != nil {
				t.Fatal(err)
			}
		}
		state, err := a.Admit(context.Background(), item, rec)
		if state != delivery.AdmissionQueued || err == nil {
			t.Fatalf("unsafe package called harness: %s %v", state, err)
		}
	}
	if calls != 0 {
		t.Fatalf("harness called %d times after file failure", calls)
	}
}
