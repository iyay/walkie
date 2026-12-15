package upkeep

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// CheckStateFolder refuses a state folder no walkie may take over: a link, a folder without
// the account file, or one that does not exist.
func CheckStateFolder(dir string) (os.FileInfo, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("no state folder given")
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("no state folder at %s", dir)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("the state folder %s is a link; resolve it first", dir)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", dir)
	}
	// Without the paired account the ownership is unknown: that is a question, not a guess.
	if _, err := os.Stat(filepath.Join(dir, "self")); err != nil {
		return nil, fmt.Errorf("the state folder %s has no account file; the installation's owner is unknown", dir)
	}
	return info, nil
}

// maxInsideSteps caps the walks in Inside. A real tree is far shallower, so a walk that
// runs this long is a loop, and the caller then refuses.
const maxInsideSteps = 128

// Inside says whether dir is parent or a folder under it. It judges by the folder a path
// reaches, not by the path as text: the path is never cleaned, so a .. part is followed by
// the system after the links before it, and a link or a different letter case cannot hide
// a folder that sits under parent. A path that cannot be checked counts as inside: the
// caller then refuses, which is the safe side.
func Inside(parent, dir string) bool {
	parentInfo, err := os.Stat(parent)
	if err != nil {
		// A folder that is not there holds nothing. Any other failure is a doubt.
		return !errors.Is(err, fs.ErrNotExist)
	}
	// A folder not made yet sits under the nearest folder that exists, so start there.
	start, climbs, ok := nearestExisting(dir)
	if !ok {
		return true
	}
	// A folder that is not there cannot be a link, so plain names in it are safe. A ..
	// in it is not: the system makes the folder before it and then follows the .. out,
	// maybe into parent. That is not judged here, so it is refused.
	if climbs {
		return true
	}
	// A file is judged by the folder that holds it. A link to a file is followed first,
	// because the file it names is the one that gets opened and deleted with its folder.
	info, err := os.Stat(start)
	if err != nil {
		return true
	}
	if !info.IsDir() {
		if start, ok = folderHolding(start); !ok {
			return true
		}
	}
	// Walk up one real parent at a time. The system resolves each ".." from the folder
	// reached so far, so no text is cleaned. The root is its own parent: that ends the walk.
	current := start
	for step := 0; step < maxInsideSteps; step++ {
		currentInfo, err := os.Stat(current)
		if err != nil {
			return true
		}
		if os.SameFile(currentInfo, parentInfo) {
			return true
		}
		up := current + string(os.PathSeparator) + ".."
		upInfo, err := os.Stat(up)
		if err != nil {
			return true
		}
		if os.SameFile(upInfo, currentInfo) {
			return false
		}
		current = up
	}
	return true
}

// nearestExisting drops the last part of path until what is left exists. The parts are cut
// off the text without cleaning it. It says in the second value whether any part it cut off
// was "..". It says false in the last value on any failure except "not there".
func nearestExisting(path string) (string, bool, bool) {
	climbs := false
	sep := string(os.PathSeparator)
	for {
		_, err := os.Stat(path)
		if err == nil {
			return path, climbs, true
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", false, false
		}
		shorter := cutLast(path)
		if shorter == path {
			return "", false, false
		}
		trimmed := strings.TrimRight(path, sep)
		if trimmed[strings.LastIndex(trimmed, sep)+1:] == ".." {
			climbs = true
		}
		path = shorter
	}
}

// folderHolding is the folder that holds the file a path reaches. A link is followed to the
// file it names, so a link outside a folder cannot hide a file inside it.
func folderHolding(file string) (string, bool) {
	for hops := 0; hops < maxInsideSteps; hops++ {
		folder := cutLast(file)
		info, err := os.Lstat(file)
		if err != nil {
			return "", false
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return folder, true
		}
		target, err := os.Readlink(file)
		if err != nil {
			return "", false
		}
		// A link that is not absolute is read from the folder the link sits in.
		if filepath.IsAbs(target) {
			file = target
		} else {
			file = folder + string(os.PathSeparator) + target
		}
	}
	return "", false
}

// cutLast drops the last part of a path by slicing the text, with no cleaning, because a
// cleaned ".." would be settled before the links in front of it were followed.
func cutLast(path string) string {
	sep := string(os.PathSeparator)
	trimmed := strings.TrimRight(path, sep)
	if trimmed == "" && path != "" {
		return sep
	}
	i := strings.LastIndex(trimmed, sep)
	if i < 0 {
		return "."
	}
	if shorter := strings.TrimRight(trimmed[:i], sep); shorter != "" {
		return shorter
	}
	return sep
}

// ResolvedPath is the absolute path of something that exists, with every link resolved. A
// relative path starts from the real working folder, so the path never names the shell's
// link. Nothing is cleaned as text first: EvalSymlinks reads each .. after the link before
// it, the way the system does. A variable only so a test can make it fail.
var ResolvedPath = func(path string) (string, error) {
	if !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		if cwd, err = filepath.EvalSymlinks(cwd); err != nil {
			return "", err
		}
		path = cwd + string(os.PathSeparator) + path
	}
	return filepath.EvalSymlinks(path)
}
