package whatsapp

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// CommunityIconDir holds one small file per workspace: the picture walkie last set.
const CommunityIconDir = "community-icon"

func CommunityIconPath(state, id string) string {
	return filepath.Join(state, CommunityIconDir, id+".json")
}

// GroupIDPattern keeps a group id safe to use as a file name. A group made years ago has the old
// form, the maker's number, a dash and the time it was made, and is just as safe.
var GroupIDPattern = regexp.MustCompile(`^[0-9]+(-[0-9]+)?@g\.us$`)

// PendingGroupIDs is the set of groups a pending record names. Such a group waits for its
// agent, so no cleanup may take it. A folder nobody can read is an error: it cannot say which
// groups are safe.
func PendingGroupIDs(dir string) (map[string]bool, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "pending-groups"))
	if os.IsNotExist(err) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read the pending groups: %w", err)
	}
	ids := make(map[string]bool, len(entries))
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok && GroupIDPattern.MatchString(id) {
			ids[id] = true
		}
	}
	return ids, nil
}

// JoinedListTrusted says whether a joined-groups list can prove that a recorded group is gone.
// A failed read, an empty list, or a list holding none of the groups the records name is more
// likely a bad answer than a phone that deleted everything, so none of them is trusted. The
// reason is the one log line the caller writes when it does not trust the list.
func JoinedListTrusted(joined map[string]string, readErr error, named []string) (bool, string) {
	if readErr != nil {
		return false, fmt.Sprintf("the joined groups could not be read: %v", readErr)
	}
	if len(joined) == 0 {
		return false, "the joined groups list is empty"
	}
	for _, id := range named {
		if _, ok := joined[id]; ok && id != "" {
			return true, ""
		}
	}
	return false, "the joined groups list holds none of the recorded groups"
}
