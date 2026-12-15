package delivery

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"walkie/internal/statedir"
)

func QueuePath(dir string, n int) string {
	return filepath.Join(dir, "sessions", strconv.Itoa(n), "queue.jsonl")
}

// HealQueue fixes session n's queue file before anything is added to it. A crash in the middle
// of a write can leave half a line at the end. The next order would be glued to it, the reader
// would skip the joined line and the next ack would drop it, so that order would be gone with
// no trace. When the file does not end in a line break or holds a line that cannot be read, it
// is written again with only the good lines, in order. Each bad line is copied to queue.bad
// first, so nothing is thrown away, and one line goes to the log. Call it with the queue lock
// of the daemon held.
func HealQueue(dir string, n int) error {
	path := QueuePath(dir, n)
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) || len(data) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	var good, bad []byte
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var item Routed
		if json.Unmarshal(line, &item) == nil && item.ID != "" {
			good = append(good, append(line, '\n')...)
		} else {
			bad = append(bad, append(line, '\n')...)
		}
	}
	if data[len(data)-1] == '\n' && len(bad) == 0 {
		return nil
	}
	if len(bad) > 0 {
		// The copy goes first: a failed copy leaves the queue as it was, so no line is lost.
		f, err := os.OpenFile(filepath.Join(filepath.Dir(path), "queue.bad"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = f.Write(bad)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "walkie: queue: session #%d had %d damaged line(s); moved them to queue.bad\n", n, bytes.Count(bad, []byte{'\n'}))
	}
	return statedir.WriteFileSynced(path, good)
}

// ReadQueueFile reads a session's queued items. Call it with the queue lock of the daemon
// held. No file is an empty queue; any other failure is an error, since ack rewrites the file
// from what this returns.
func ReadQueueFile(dir string, n int) ([]Routed, error) {
	f, err := os.Open(QueuePath(dir, n))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Routed
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var r Routed
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.ID != "" {
			out = append(out, r)
		}
	}
	return out, sc.Err()
}
