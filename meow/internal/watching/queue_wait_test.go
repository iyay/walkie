package watching

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"walkie/internal/daemonapi"
)

func TestIsWalkieSideFailure(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"no daemon", daemonapi.ErrNoDaemon, true},
		{"no answer, EOF", fmt.Errorf("%w: %w", ErrNoAnswer, io.EOF), true},
		{"no answer, wrapped again", fmt.Errorf("outer: %w", fmt.Errorf("%w: %w", ErrNoAnswer, io.ErrUnexpectedEOF)), true},
		{"a wait is already open", errors.New("session 1 already has a wait open"), true},
		{"another watcher holds the session", errors.New("session #1 already has a watcher"), false},
		{"daemon says bad request", errors.New("bad request"), false},
		{"ack not confirmed", errors.New("ack not confirmed: EOF"), false},
		{"stop", ErrWatchStopped, false},
		{"idle", ErrWatchIdle, false},
		{"cancelled", context.Canceled, false},
		{"empty error", errors.New(""), false},
	}
	for _, tc := range cases {
		if got := IsWalkieSideFailure(tc.err); got != tc.want {
			t.Errorf("%s: IsWalkieSideFailure(%q) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}
