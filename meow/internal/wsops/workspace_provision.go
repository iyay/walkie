package wsops

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// RecordWorkspaceCommunity writes a community onto its workspace record and never clears one
// that is already there: another workspace's ownership is not this call's to change.
func RecordWorkspaceCommunity(dir string, id, group string) error {
	_, err := workspaces.UpdateCheck(dir, id, func(w *workspaces.Workspace) error {
		if w.Community != "" && w.Community != group {
			return fmt.Errorf("workspace %s already owns community %s", id, w.Community)
		}
		w.Community = group
		w.Stage = StageCommunity
		w.Detail = ""
		return nil
	})
	return err
}

// FindAnnouncement is the one default subgroup that hangs under this community. Zero or more
// than one is refused: picking one by name or by order would bind the wrong chat.
func FindAnnouncement(ctx context.Context, wa whatsapp.Service, community string) (string, error) {
	d, ok := wa.(GroupDirectory)
	if !ok {
		return "", errors.New("this WhatsApp connection cannot list subgroups")
	}
	ids, err := d.SubGroups(ctx, community)
	if err != nil {
		return "", fmt.Errorf("cannot list subgroups: %v", brief.Line(err.Error()))
	}
	var found []string
	var problems []string
	for _, id := range ids {
		facts, err := d.GroupFacts(ctx, id)
		if err != nil {
			problems = append(problems, brief.Line(id)+": "+brief.Line(err.Error()))
			continue
		}
		if facts.Parent != community {
			continue
		}
		if facts.Default {
			found = append(found, id)
		}
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(found) == 0:
		if len(problems) > 0 {
			return "", errors.New("cannot read the community's groups: " + strings.Join(problems, "; "))
		}
		return "", errors.New("no default Announcement subgroup under " + brief.Line(community))
	default:
		return "", fmt.Errorf("%d default Announcement subgroups; refusing to pick one", len(found))
	}
}

// CommunityGone says whether the community on record no longer exists. Only a definite 404
// counts: any other failure is reported and the record is left alone, because a flaky link
// must never replace a community that still exists.
func CommunityGone(ctx context.Context, wa whatsapp.Service, community string) (bool, error) {
	d, ok := wa.(GroupDirectory)
	if !ok {
		return false, errors.New("this WhatsApp connection cannot list subgroups")
	}
	if _, err := d.SubGroups(ctx, community); err != nil {
		if chatgroups.MissingGroup(err) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}

// RecordWorkspaceGroup adds one group to a workspace's record, after checking the parent
// WhatsApp reports for it.
func RecordWorkspaceGroup(ctx context.Context, wa whatsapp.Service, dir string, w workspaces.Workspace, group string) error {
	d, ok := wa.(GroupDirectory)
	if !ok {
		return errors.New("this WhatsApp connection cannot read group facts")
	}
	facts, err := d.GroupFacts(ctx, group)
	if err != nil {
		return fmt.Errorf("cannot read group %s: %v", group, err)
	}
	if facts.Parent != w.Community {
		return fmt.Errorf("%w: it hangs under %s", ErrGroupMoved, brief.Line(facts.Parent))
	}
	return workspaces.AddWorkspaceGroup(dir, w.ID, group)
}
