package wiring

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// A settings file belongs to the user. walkie changes only its own hook entries in it, keeps
// every other key and number as written, copies the old file to a backup first, and leaves
// alone any file it does not fully understand. Strings keep their text, but an escape like
// \u00e9 comes back as the letter itself, and bytes that are not valid text come back as the
// replacement mark. The backup keeps the exact old bytes.

// SymlinkReason is why walkie leaves a linked settings file alone: writing through the link
// would change a file somewhere else, and replacing the link would break the user's setup.
const SymlinkReason = "it is a symlink; walkie does not write through it"

// wiringWrite is what one settings write did.
type wiringWrite struct {
	Changes int
	// Backup is empty when the file did not exist before.
	Backup  string
	Created bool
}

// WriteHookWiring adds the rows not wired yet to the settings file at path, gives walkie's own
// entries that still have an old matcher the new one, and drops the hook entries that run a
// file in removedHooks. It reads the file at the moment it writes,
// so a change another tool made meanwhile is kept. When nothing needs to change, it writes
// nothing and makes no backup.
func WriteHookWiring(home, path string, add []Row, removedHooks []string, now time.Time) (wiringWrite, error) {
	info, err := os.Lstat(path)
	created := errors.Is(err, fs.ErrNotExist)
	data := []byte("{}")
	mode := os.FileMode(0600)
	switch {
	case created:
	case err != nil:
		return wiringWrite{}, fmt.Errorf("%s was left as it was: %v", path, err)
	case info.Mode()&os.ModeSymlink != 0:
		return wiringWrite{}, fmt.Errorf("%s was left as it was: %s", path, SymlinkReason)
	case !info.Mode().IsRegular():
		return wiringWrite{}, fmt.Errorf("%s was left as it was: it is not a regular file", path)
	default:
		mode = info.Mode().Perm()
		if data, err = os.ReadFile(path); err != nil {
			return wiringWrite{}, fmt.Errorf("%s was left as it was: %v", path, err)
		}
	}
	root, err := decodeHookSettings(data)
	if err != nil {
		return wiringWrite{}, fmt.Errorf("%s was left as it was: it is not valid hook settings: %v", path, err)
	}
	hooks, _ := root.vals["hooks"].(*jsonObject)
	if hooks == nil {
		// A missing or null hooks key means no hooks yet. It goes in the file only if a hook is added.
		hooks = &jsonObject{vals: map[string]any{}}
	}
	gone := map[string]bool{}
	for _, p := range removedHooks {
		gone[filepath.Clean(p)] = true
	}
	changes := removeHookEntries(home, hooks, gone) + addHookEntries(home, hooks, add) + updateOldMatchers(home, hooks, add)
	if changes == 0 {
		return wiringWrite{}, nil
	}
	root.set("hooks", hooks)
	var out bytes.Buffer
	encodeOrdered(&out, root, "")
	out.WriteString("\n")

	result := wiringWrite{Changes: changes, Created: created}
	if created {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return wiringWrite{}, fmt.Errorf("%s was not created: %v", path, err)
		}
	} else {
		result.Backup = fmt.Sprintf("%s.walkie-%s.bak", path, now.UTC().Format("20060102T150405Z"))
		if err := writeSettingsBackup(result.Backup, data, mode); err != nil {
			return wiringWrite{}, fmt.Errorf("%s was left as it was: the backup %s could not be made: %v", path, result.Backup, err)
		}
	}
	if err := replaceSettings(path, out.Bytes(), mode); err != nil {
		return wiringWrite{}, fmt.Errorf("%s was left as it was: %v", path, err)
	}
	return result, nil
}

// removeHookEntries drops the hook objects whose command runs a file in gone, then the
// entries and events that this leaves empty. Entries that were empty already stay, because
// walkie did not make them. It returns how many hook objects it dropped.
func removeHookEntries(home string, hooks *jsonObject, gone map[string]bool) int {
	dropped := 0
	for _, event := range append([]string(nil), hooks.keys...) {
		entries, ok := hooks.vals[event].([]any)
		if !ok {
			continue
		}
		kept := []any{}
		for _, e := range entries {
			entry := asObject(e)
			list, ok := entry.listAt("hooks")
			if !ok {
				kept = append(kept, e)
				continue
			}
			keptHooks := []any{}
			for _, h := range list {
				if command, ok := asObject(h).stringAt("command"); ok && gone[ExpandHome(home, command)] {
					dropped++
					continue
				}
				keptHooks = append(keptHooks, h)
			}
			switch {
			case len(keptHooks) == len(list):
				kept = append(kept, e)
			case len(keptHooks) > 0:
				entry.vals["hooks"] = keptHooks
				kept = append(kept, entry)
			}
		}
		switch {
		case len(kept) == len(entries):
		case len(kept) == 0:
			hooks.remove(event)
		default:
			hooks.vals[event] = kept
		}
	}
	return dropped
}

// addHookEntries puts an entry for each row at the end of its event, unless the event runs
// that hook already. It returns how many entries it added.
func addHookEntries(home string, hooks *jsonObject, rows []Row) int {
	added := 0
	for _, row := range rows {
		entries, _ := hooks.vals[row.Event].([]any)
		if runsHook(home, entries, filepath.Join(home, row.Hook)) {
			continue
		}
		command := &jsonObject{vals: map[string]any{}}
		command.set("type", "command")
		command.set("command", row.command())
		if t := row.timeout(); t > 0 {
			command.set("timeout", json.Number(strconv.Itoa(t)))
		}
		entry := &jsonObject{vals: map[string]any{}}
		if row.Matcher != "" {
			entry.set("matcher", row.Matcher)
		}
		entry.set("hooks", []any{command})
		hooks.set(row.Event, append(entries, entry))
		added++
	}
	return added
}

// updateOldMatchers gives each entry of walkie's own that still has the matcher an earlier
// walkie wrote the matcher its row has now. Any other matcher is the user's and stays. It
// returns how many entries it changed.
func updateOldMatchers(home string, hooks *jsonObject, rows []Row) int {
	changed := 0
	for _, row := range rows {
		old := row.oldMatcher()
		if old == "" {
			continue
		}
		entries, _ := hooks.vals[row.Event].([]any)
		for _, e := range entries {
			entry := asObject(e)
			if matcher, _ := entry.stringAt("matcher"); matcher != old || !ownEntry(home, entry, filepath.Join(home, row.Hook)) {
				continue
			}
			entry.set("matcher", row.Matcher)
			changed++
		}
	}
	return changed
}

// ownEntry says whether the entry runs this hook file and nothing else, as walkie writes it.
// A second hook in it was put there by hand, and a new matcher would change when that one runs.
func ownEntry(home string, entry *jsonObject, hook string) bool {
	list, _ := entry.listAt("hooks")
	return len(list) == 1 && runsHook(home, []any{entry}, hook)
}

// runsHook says whether any entry of one event runs the hook file.
func runsHook(home string, entries []any, hook string) bool {
	for _, e := range entries {
		list, _ := asObject(e).listAt("hooks")
		for _, h := range list {
			if command, ok := asObject(h).stringAt("command"); ok && ExpandHome(home, command) == hook {
				return true
			}
		}
	}
	return false
}

// writeSettingsBackup copies the old settings next to the file. It never replaces a file
// already there, because that could be an older backup the user still needs.
func writeSettingsBackup(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		// The open mode is cut by the umask, so set it again.
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		// Only this half-written copy goes; it is not an older backup.
		os.Remove(path)
	}
	return err
}

// replaceSettings writes to a temp file beside path and renames it over path, so the
// settings hold either the old bytes or all of the new ones, never half.
func replaceSettings(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// jsonObject keeps an object's keys in the order the file has them, so a rewrite does not
// shuffle the user's settings.
type jsonObject struct {
	keys []string
	vals map[string]any
}

// set changes a value in place, or adds a new key at the end.
func (o *jsonObject) set(key string, v any) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = v
}

func (o *jsonObject) remove(key string) {
	delete(o.vals, key)
	keys := []string{}
	for _, k := range o.keys {
		if k != key {
			keys = append(keys, k)
		}
	}
	o.keys = keys
}

// asObject is v as an object, or nil when it is null or some other value.
func asObject(v any) *jsonObject {
	o, _ := v.(*jsonObject)
	return o
}

// listAt and stringAt read one key of an object that may be null.
func (o *jsonObject) listAt(key string) ([]any, bool) {
	if o == nil {
		return nil, false
	}
	list, ok := o.vals[key].([]any)
	return list, ok
}

func (o *jsonObject) stringAt(key string) (string, bool) {
	if o == nil {
		return "", false
	}
	s, ok := o.vals[key].(string)
	return s, ok
}

// decodeHookSettings reads a settings file only when walkie can rewrite it safely: the hook
// shape readHookCommands accepts, an object at the top, and no key written twice.
func decodeHookSettings(data []byte) (*jsonObject, error) {
	if err := json.Unmarshal(data, &hookSettings{}); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	// UseNumber keeps each number as written, so 1.50 does not come back as 1.5.
	dec.UseNumber()
	v, err := decodeOrdered(dec)
	if err != nil {
		return nil, err
	}
	root, ok := v.(*jsonObject)
	if !ok {
		return nil, errors.New("the file is not a JSON object")
	}
	return root, nil
}

// decodeOrdered reads one JSON value, keeping object keys in order. Values come back as
// *jsonObject, []any, string, json.Number, bool or nil.
func decodeOrdered(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	if delim == '[' {
		list := []any{}
		for dec.More() {
			v, err := decodeOrdered(dec)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err := dec.Token()
		return list, err
	}
	obj := &jsonObject{vals: map[string]any{}}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key := keyTok.(string)
		// A key written twice has two values, and a rewrite can keep only one of them.
		if _, twice := obj.vals[key]; twice {
			return nil, fmt.Errorf("the key %q is written twice", key)
		}
		v, err := decodeOrdered(dec)
		if err != nil {
			return nil, err
		}
		obj.set(key, v)
	}
	_, err = dec.Token()
	return obj, err
}

// encodeOrdered writes one value with two-space indent. indent is the indent of the line
// the value starts on.
func encodeOrdered(out *bytes.Buffer, v any, indent string) {
	inner := indent + "  "
	switch t := v.(type) {
	case *jsonObject:
		if len(t.keys) == 0 {
			out.WriteString("{}")
			return
		}
		out.WriteString("{\n")
		for i, k := range t.keys {
			out.WriteString(inner)
			encodeString(out, k)
			out.WriteString(": ")
			encodeOrdered(out, t.vals[k], inner)
			if i < len(t.keys)-1 {
				out.WriteString(",")
			}
			out.WriteString("\n")
		}
		out.WriteString(indent + "}")
	case []any:
		if len(t) == 0 {
			out.WriteString("[]")
			return
		}
		out.WriteString("[\n")
		for i, item := range t {
			out.WriteString(inner)
			encodeOrdered(out, item, inner)
			if i < len(t)-1 {
				out.WriteString(",")
			}
			out.WriteString("\n")
		}
		out.WriteString(indent + "]")
	case string:
		encodeString(out, t)
	case json.Number:
		out.WriteString(t.String())
	case bool:
		fmt.Fprint(out, t)
	default:
		out.WriteString("null")
	}
}

// encodeString writes a JSON string without turning <, > and & into \u escapes, so the
// user's text reads the same after the rewrite.
func encodeString(out *bytes.Buffer, s string) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	// A string always encodes.
	_ = enc.Encode(s)
	out.Write(bytes.TrimSuffix(b.Bytes(), []byte("\n")))
}
