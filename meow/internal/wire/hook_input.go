package wire

import (
	"errors"
	"io"
)

// HookInputLimit is the most a walkie hook reads from its harness. The input holds the whole
// last reply or the whole tool input, a Write or a patch, so it can be large. The limit is
// still there so a hook never eats memory without end.
const HookInputLimit = 8 << 20

// ErrHookInputTooLong says the hook input was over HookInputLimit.
var ErrHookInputTooLong = errors.New("hook input is over the limit")

// ReadHookInput reads a hook's whole input. Input over the limit is an error, never a cut part
// that looks whole.
func ReadHookInput(in io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(in, HookInputLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > HookInputLimit {
		return nil, ErrHookInputTooLong
	}
	return data, nil
}
