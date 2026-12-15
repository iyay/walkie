package clienv

import (
	"os"
	"path/filepath"
	"strings"
)

// GroupsIn reads state/groups of state folder dir. The CLI reads it too, to tell a live
// group from one already left. The file keeps one id per line; the first line marked
// "community " is the community. Only ids in this file are ever a send target.
func GroupsIn(dir string) (map[string]bool, string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "groups"))
	if err != nil && !os.IsNotExist(err) {
		return nil, "", err
	}
	set, community := map[string]bool{}, ""
	for _, line := range strings.Split(string(data), "\n") {
		if id, ok := strings.CutPrefix(line, "community "); ok {
			community = id
		} else if line != "" {
			set[line] = true
		}
	}
	return set, community, nil
}
