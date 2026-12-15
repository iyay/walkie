package terminals

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// typedCalls records every command TypeInto runs, and fails the call whose position is in fail.
type typedCalls struct {
	argv [][]string
	fail int
}

func (c *typedCalls) run(_ context.Context, argv []string, _ string) (string, error) {
	c.argv = append(c.argv, argv)
	if len(c.argv) == c.fail {
		return "", errors.New("pane is gone")
	}
	return "", nil
}

// Each backend types the text as literal text, then presses Enter, as two argv lists with no
// shell in between. Text that looks like a flag or holds shell characters arrives unchanged.
func TestTypeIntoSendsLiteralTextThenEnter(t *testing.T) {
	rex := PaneRecord{Backend: "rex", Pane: "block:b", Session: "session:s", Socket: "unix:///tmp/r.sock", Program: "/opt/rex"}
	for _, text := range []string{"/new", "say 'hi' \"there\"", "$HOME; rm x", "-n --help"} {
		for name, tc := range map[string]struct {
			pane PaneRecord
			want [][]string
		}{
			"tmux": {PaneRecord{Backend: "tmux", Pane: "%4"}, [][]string{
				{"tmux", "-u", "send-keys", "-t", "%4", "-l", "--", text},
				{"tmux", "-u", "send-keys", "-t", "%4", "Enter"},
			}},
			"herdr": {PaneRecord{Backend: "herdr", Pane: "p_1"}, [][]string{
				{"herdr", "pane", "send-text", "p_1", text},
				{"herdr", "pane", "send-keys", "p_1", "enter"},
			}},
			"rex": {rex, [][]string{
				{"/opt/rex", "--autostart=false", "-S", "unix:///tmp/r.sock", "send", "-s", "session:s", "-b", "block:b", "--", text},
				{"/opt/rex", "--autostart=false", "-S", "unix:///tmp/r.sock", "send-key", "-s", "session:s", "-b", "block:b", "enter"},
			}},
		} {
			t.Run(name+" "+text, func(t *testing.T) {
				calls := &typedCalls{}
				if err := TypeInto(context.Background(), calls.run, tc.pane, text); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(calls.argv, tc.want) {
					t.Fatalf("ran %q\nwant %q", calls.argv, tc.want)
				}
			})
		}
	}
}

// A failed first call never presses Enter: half a command must not run.
func TestTypeIntoStopsBeforeEnterWhenTypingFails(t *testing.T) {
	for _, pane := range []PaneRecord{
		{Backend: "tmux", Pane: "%4"},
		{Backend: "herdr", Pane: "p_1"},
		{Backend: "rex", Pane: "block:b", Session: "session:s", Socket: "unix:///tmp/r.sock"},
	} {
		t.Run(pane.Backend, func(t *testing.T) {
			calls := &typedCalls{fail: 1}
			err := TypeInto(context.Background(), calls.run, pane, "/new")
			if err == nil || !strings.Contains(err.Error(), "pane is gone") {
				t.Fatalf("err = %v, want the typing error", err)
			}
			if len(calls.argv) != 1 {
				t.Fatalf("ran %d commands after a failed type, want 1: %q", len(calls.argv), calls.argv)
			}
		})
	}
}

// A pane walkie cannot type into is refused before any command runs.
func TestTypeIntoRefusesUnknownBackends(t *testing.T) {
	for _, pane := range []PaneRecord{{}, {Backend: "kitty", Pane: "1"}, {Backend: "tmux"}} {
		calls := &typedCalls{}
		if err := TypeInto(context.Background(), calls.run, pane, "/new"); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("pane %+v: err = %v, want ErrUnsupported", pane, err)
		}
		if len(calls.argv) != 0 {
			t.Fatalf("pane %+v ran %q", pane, calls.argv)
		}
	}
}

// A steer presses one Esc in the agent's pane: one key, no text and no Enter, so nothing the
// user typed is sent. Only the panes walkie can read get it.
func TestPressEscapeSendsOneEscKey(t *testing.T) {
	rex := PaneRecord{Backend: "rex", Pane: "block:b", Session: "session:s", Socket: "unix:///tmp/r.sock", Program: "/opt/rex"}
	for name, tc := range map[string]struct {
		pane PaneRecord
		want [][]string
	}{
		"tmux": {PaneRecord{Backend: "tmux", Pane: "%4"}, [][]string{{"tmux", "-u", "send-keys", "-t", "%4", "Escape"}}},
		"rex": {rex, [][]string{
			{"/opt/rex", "--autostart=false", "-S", "unix:///tmp/r.sock", "send-key", "-s", "session:s", "-b", "block:b", "escape"},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			calls := &typedCalls{}
			if err := PressEscape(context.Background(), calls.run, tc.pane); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(calls.argv, tc.want) {
				t.Fatalf("ran %q\nwant %q", calls.argv, tc.want)
			}
		})
	}
}

// A failed key press comes back as an error, so the steer can fall back.
func TestPressEscapeReturnsTheRunnerError(t *testing.T) {
	for _, pane := range []PaneRecord{
		{Backend: "tmux", Pane: "%4"},
		{Backend: "rex", Pane: "block:b", Session: "session:s", Socket: "unix:///tmp/r.sock"},
	} {
		calls := &typedCalls{fail: 1}
		if err := PressEscape(context.Background(), calls.run, pane); err == nil || !strings.Contains(err.Error(), "pane is gone") {
			t.Fatalf("%s: err = %v, want the runner error", pane.Backend, err)
		}
	}
}

// Herdr cannot be read yet, so it gets no Esc; nor does a pane with no id or another backend.
func TestPressEscapeRefusesPanesWalkieCannotRead(t *testing.T) {
	for _, pane := range []PaneRecord{{}, {Backend: "herdr", Pane: "p_1"}, {Backend: "kitty", Pane: "1"}, {Backend: "tmux"}} {
		calls := &typedCalls{}
		if err := PressEscape(context.Background(), calls.run, pane); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("pane %+v: err = %v, want ErrUnsupported", pane, err)
		}
		if len(calls.argv) != 0 {
			t.Fatalf("pane %+v ran %q", pane, calls.argv)
		}
	}
}
