package app

import (
	"testing"

	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// Two starts that both saw no record end with one record: the first one's. The second never
// writes a blank record over it, and gets the one that is there.
func TestCreateWorkspaceKeepsTheFirstRecord(t *testing.T) {
	_, _, dir := newTestServer(t)
	const id = "ws_ab12cd34ef56ab78"
	first := workspaces.Workspace{ID: id, Root: t.TempDir(), Name: "proj", Kind: "dir", Dispatcher: "Codex"}
	second := first
	got, created, err := wsops.CreateWorkspaceIfNone(dir, first)
	if err != nil || !created || got.Community != "" {
		t.Fatalf("first: %+v %v %v", got, created, err)
	}
	// The first start goes on and fills its record.
	if _, err := workspaces.Update(dir, id, func(w *workspaces.Workspace) { w.Community = "120363000000000071@g.us" }); err != nil {
		t.Fatal(err)
	}
	got, created, err = wsops.CreateWorkspaceIfNone(dir, second)
	if err != nil || created || got.Community != "120363000000000071@g.us" {
		t.Fatalf("second: %+v %v %v", got, created, err)
	}
	saved, err := workspaces.LoadIn(dir, id)
	if err != nil || saved.Community != "120363000000000071@g.us" {
		t.Fatalf("record %+v %v", saved, err)
	}
}
