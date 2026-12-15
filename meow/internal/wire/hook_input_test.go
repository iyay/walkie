package wire

import (
	"errors"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReadHookInputReadsAllOrSaysWhy(t *testing.T) {
	broken := errors.New("pipe broke")
	cases := []struct {
		name    string
		in      string
		fail    bool
		wantErr error
	}{
		{"empty", "", false, nil},
		{"short", `{"session_id":"c-1"}`, false, nil},
		{"exactly the limit", strings.Repeat("a", HookInputLimit), false, nil},
		{"one byte over", strings.Repeat("a", HookInputLimit+1), false, ErrHookInputTooLong},
		{"a read error", "", true, broken},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var r = strings.NewReader(tc.in)
			got, err := ReadHookInput(r)
			if tc.fail {
				got, err = ReadHookInput(iotest.ErrReader(broken))
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && string(got) != tc.in {
				t.Fatalf("read %d bytes, want all %d", len(got), len(tc.in))
			}
			if tc.wantErr != nil && got != nil {
				t.Fatalf("read %d bytes with an error, want none", len(got))
			}
		})
	}
}
