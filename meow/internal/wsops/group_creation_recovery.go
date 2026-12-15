package wsops

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// Resolving an uncertain creation is a person's decision, bound to one account and one exact
// attempt. Nothing here retries a create, and nothing shortens a cooldown: an attempt can only
// end with a group the account really joined, or with the user's own checked conclusion.

// groupCreator is the part of WhatsApp a recovery check needs.
type groupCreator interface {
	// JoinedGroups lists the groups this account is in, by id, with their names.
	JoinedGroups(ctx context.Context) (map[string]string, error)
}

// ResolveCreation handles one explicit resolution of the open attempt.
func ResolveCreation(ctx context.Context, wa whatsapp.Service, dir string, r wire.Request, guard *chatgroups.CreationStore, set map[string]bool, community string) daemonapi.Response {
	g, err := guard.Load()
	if err != nil {
		return daemonapi.Fail("the group creation guard is unreadable: " + brief.Line(err.Error()))
	}
	if g.Attempt == "" {
		return daemonapi.Fail("no group creation attempt is unresolved")
	}
	if r.To != "" && r.To != g.Attempt {
		return daemonapi.Fail("attempt " + brief.Line(r.To) + " is not the open one")
	}
	answer := r.Name
	if answer == "not-created" || r.Parts["not_created"] == "1" {
		// The daemon knows it made a group. While the account still has it, saying "not
		// created" would discard a real group and the next start would make a duplicate.
		// A group the user deleted or left can never be recorded, so then the answer is honest.
		if g.GroupID != "" {
			joined, err := JoinedGroups(ctx, wa)
			if err != nil {
				return daemonapi.Fail("cannot check the account's groups: " + brief.Line(err.Error()))
			}
			if _, still := joined[g.GroupID]; still {
				return daemonapi.Fail("attempt " + g.Attempt + " returned group " + g.GroupID + "; resolve it with --group " + g.GroupID)
			}
		}
		// The user checked and the group was not made. The cooldown, if one runs, stays.
		if err := guard.Finish(g.Attempt); err != nil {
			return daemonapi.Fail("cannot record the resolution: " + brief.Line(err.Error()))
		}
		return daemonapi.Response{OK: true, Status: "recorded as not created"}
	}
	group := strings.TrimSpace(answer)
	if group == "" {
		return daemonapi.Fail("resolve needs a group id or not-created")
	}
	if !strings.HasSuffix(group, "@g.us") || strings.ContainsAny(group, " \t\n/") {
		return daemonapi.Fail("not a group id: " + brief.Line(group))
	}
	// The group must really be one this account joined, and it must be the group this attempt
	// asked for: a label or a guess is never enough.
	joined, err := JoinedGroups(ctx, wa)
	if err != nil {
		return daemonapi.Fail("cannot check the account's groups: " + brief.Line(err.Error()))
	}
	name, ok := joined[group]
	if !ok {
		return daemonapi.Fail("the account is not in " + group + "; nothing was recorded")
	}
	// The id the daemon itself recorded proves this is the attempt's group, whatever the
	// group was renamed to. Any other group must still match the requested name.
	if g.GroupID != group && g.Name != "" && strings.TrimSpace(name) != strings.TrimSpace(g.Name) {
		return daemonapi.Fail("group " + group + " is named " + brief.Line(name) + ", not " + brief.Line(g.Name) + "; nothing was recorded")
	}
	// It is this attempt's group. Record it as walkie's own before clearing the attempt: a
	// recovered community is the one this daemon keeps, and a recovered session group joins
	// the owned set.
	if g.Operation == "mkcommunity" {
		if g.Workspace != "" {
			// A workspace community goes back to its own workspace, never to the legacy
			// single-community file another workspace may already name.
			if err := RecordWorkspaceCommunity(dir, g.Workspace, group); err != nil {
				return daemonapi.Fail("community " + group + " found but not recorded for " + brief.Line(g.Workspace) + ": " + brief.Line(err.Error()))
			}
		} else if err := clienv.SaveGroups(dir, set, group); err != nil {
			return daemonapi.Fail("community " + group + " found but not saved: " + brief.Line(err.Error()))
		}
	} else {
		set[group] = true
		if err := clienv.SaveGroups(dir, set, community); err != nil {
			return daemonapi.Fail("group " + group + " found but not saved: " + brief.Line(err.Error()))
		}
		// A recovered group with no session left is kept for explicit cleanup, never attached
		// to some other session by guesswork.
		if !clienv.GroupHasSession(dir, group) {
			workspaces.AddOrphanGroup(dir, group)
		}
	}
	if err := guard.Finish(g.Attempt); err != nil {
		return daemonapi.Fail("group " + group + " saved, but the attempt not cleared: " + brief.Line(err.Error()))
	}
	return daemonapi.Response{OK: true, ID: group, Status: "recorded as created"}
}

// JoinedGroups asks WhatsApp for the groups this account is in.
func JoinedGroups(ctx context.Context, wa whatsapp.Service) (map[string]string, error) {
	if j, ok := wa.(groupCreator); ok {
		return j.JoinedGroups(ctx)
	}
	return nil, fmt.Errorf("this WhatsApp connection cannot list groups")
}

// JoinedGroupsAnswer tells doctor which recorded groups WhatsApp no longer has. It reads the
// same ids and uses the same trust rule as the drop of gone groups, so the two agree. It
// changes nothing. Only ids go back: the group names stay in the daemon.
func JoinedGroupsAnswer(ctx context.Context, wa whatsapp.Service, dir string) daemonapi.Response {
	untrusted := func(why string) daemonapi.Response {
		return daemonapi.Response{OK: true, Status: "untrusted", Parts: map[string]string{"reason": why}}
	}
	// The raw errors can hold a home path or a server address, and doctor prints the reason,
	// so the answer carries a short reason only.
	scan, err := chatgroups.ReadGoneScan(dir)
	if err != nil {
		return untrusted("the saved state cannot be read")
	}
	named := scan.Named()
	joined, readErr := JoinedGroups(ctx, wa)
	if readErr != nil {
		return untrusted("the joined groups could not be read")
	}
	if ok, why := whatsapp.JoinedListTrusted(joined, readErr, named); !ok {
		return untrusted(why)
	}
	var missing []string
	for _, id := range named {
		if _, ok := joined[id]; id != "" && !ok && !slices.Contains(missing, id) {
			missing = append(missing, id)
		}
	}
	slices.Sort(missing)
	return daemonapi.Response{OK: true, Status: "trusted", Parts: map[string]string{"missing": strings.Join(missing, " ")}}
}
