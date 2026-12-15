package watching

import (
	"context"
	"errors"
	"fmt"
	"io"

	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
)

// StdoutAdapter writes the reply where the agent reads it. The write is the handoff, but it
// proves nothing: only the agent's own confirmation in `walkie replies accepted` does.
type StdoutAdapter struct{ Out io.Writer }

func (a StdoutAdapter) Admit(_ context.Context, item delivery.Routed, rec delivery.Record) (delivery.Admission, error) {
	fmt.Fprintln(a.Out, harnesskit.ReplyLine(item, rec))
	return delivery.AdmissionUncertain, nil
}

// ErrAlreadyWatched refuses a second watcher. The session is still watched by the first.
var ErrAlreadyWatched = errors.New("already has a watcher")
