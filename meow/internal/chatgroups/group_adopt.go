package chatgroups

import (
	"context"
	"fmt"
	"os"
	"time"

	"walkie/internal/brief"
	"walkie/internal/whatsapp"
)

// MadeByUser says whether the linked account made the group. An empty value never matches.
func MadeByUser(wa whatsapp.Service, senders []string) bool {
	user, lid := wa.Self()
	for _, id := range senders {
		if id != "" && (id == user || id == lid) {
			return true
		}
	}
	return false
}

// RenameTimeout bounds one phone group rename.
var RenameTimeout = 10 * time.Second

// RenameGroup changes the name the phone shows, and only logs a failure: the name is a nicety and
// the launch must go on.
func RenameGroup(wa whatsapp.Service, group, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), RenameTimeout)
	defer cancel()
	if err := wa.Rename(ctx, group, name); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: phone group name:", brief.Line(err.Error()))
	}
	ShowCreating(ctx, wa, group, name)
}
