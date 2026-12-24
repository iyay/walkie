package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This catches arming for an unowned group or exposing an existing file.
func TestGroupActivityProbeTarget(t *testing.T) {
	for _, tc := range []string{"disabled", "invalid", "missing", "malformed", "unowned", "existing", "symlink", "unwritable", "owned"} {
		t.Run(tc, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			d := newCLI(dir).SessionDir(4)
			if err := os.MkdirAll(d, 0700); err != nil {
				t.Fatal(err)
			}
			group := firstGroup
			if tc == "malformed" {
				group = "not-a-jid"
			}
			if tc != "missing" {
				if err := os.WriteFile(filepath.Join(d, "group"), []byte(group), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc != "unowned" {
				ownGroup(t, s)
			}
			path := filepath.Join(d, "activity-probe.jsonl")
			if tc == "existing" {
				if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "symlink" {
				if err := os.Symlink(filepath.Join(d, "group"), path); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "unwritable" {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			setting := "4"
			if tc == "disabled" {
				setting = ""
			}
			if tc == "invalid" {
				setting = "5"
			}
			p, err := openGroupActivityProbe(s, setting, func(string) {})
			if tc == "disabled" {
				if err != nil || p != nil {
					t.Fatalf("disabled: %v %v", p, err)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("disabled created log: %v", err)
				}
			} else if tc == "owned" {
				if err != nil {
					t.Fatal(err)
				}
				p.Close()
				st, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if st.Mode().Perm() != 0600 {
					t.Fatalf("permissions: %v", st.Mode())
				}
			} else {
				if p != nil {
					p.Close()
					t.Fatal("invalid target armed")
				}
				if err == nil {
					t.Fatal("invalid target accepted")
				}
				if strings.Contains(err.Error(), group) {
					t.Fatal("error exposes target")
				}
				if tc == "existing" {
					data, _ := os.ReadFile(path)
					if string(data) != "keep" {
						t.Fatal("existing log overwritten")
					}
				}
			}
		})
	}
}

type probeBuffer struct{ bytes.Buffer }

func (*probeBuffer) Close() error { return nil }
