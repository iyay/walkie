package app

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"walkie/internal/parking"
	"walkie/internal/workspaces"
)

func parkedTestID(n int) string { return fmt.Sprintf("1203630000000007%02d@g.us", n) }

func TestParkedListUnreadableIsAnError(t *testing.T) {
	for name, body := range map[string]string{
		"bad json":     "{not json",
		"duplicate id": `[{"id":"a@g.us","number":1,"parked":"2026-11-25T20:00:00Z"},{"id":"a@g.us","number":2,"parked":"2026-11-25T20:00:00Z"}]`,
		"bad number":   `[{"id":"a@g.us","number":0,"parked":"2026-11-25T20:00:00Z"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, parking.ParkedGroupsFile)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := parking.LoadParked(dir); err == nil {
				t.Fatal("an unreadable list must be an error, never an empty list")
			}
			if _, err := parking.HasParked(dir, "a@g.us"); err == nil {
				t.Fatal("has must pass the read error up")
			}
			if _, err := freeParkedNumber(dir); err == nil {
				t.Fatal("a free number must not be handed out from an unreadable list")
			}
			if err := addParked(dir, workspaces.ParkedGroup{ID: "b@g.us", Number: 1, Parked: time.Now()}); err == nil {
				t.Fatal("add must refuse while the list cannot be read")
			}
			if err := removeParked(dir, "a@g.us"); err == nil {
				t.Fatal("remove must refuse while the list cannot be read")
			}
			if got, _ := os.ReadFile(path); string(got) != body {
				t.Fatalf("the unreadable file was rewritten: %q", got)
			}
		})
	}
}

// A claimed group may come back when its start fails, so it keeps its number while it is away.
func TestParkedListNumbersCountClaims(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC)
	if err := addParked(dir, workspaces.ParkedGroup{ID: parkedTestID(1), Number: 1, Parked: at}); err != nil {
		t.Fatal(err)
	}
	claims := []workspaces.ParkedClaim{
		{ParkedGroup: workspaces.ParkedGroup{ID: parkedTestID(2), Number: 2, Parked: at}, Claimed: at},
		{ParkedGroup: workspaces.ParkedGroup{ID: parkedTestID(4), Number: 4, Parked: at}, Claimed: at},
	}
	if err := parking.SaveClaims(dir, claims); err != nil {
		t.Fatal(err)
	}
	// Claims files written before the move keep the group's fields at the top of each entry.
	// The file must keep that shape, and reading it back must give the same claims.
	stamp := `"2026-11-25T20:00:00Z"`
	flat := `[{"id":"` + parkedTestID(2) + `","number":2,"parked":` + stamp + `,"claimed":` + stamp + `},` +
		`{"id":"` + parkedTestID(4) + `","number":4,"parked":` + stamp + `,"claimed":` + stamp + `}]`
	saved, err := os.ReadFile(filepath.Join(dir, workspaces.ParkedClaimsFile))
	if err != nil || string(saved) != flat {
		t.Fatalf("claims file = %s %v, want %s", saved, err, flat)
	}
	if back, err := workspaces.LoadClaims(dir); err != nil || !reflect.DeepEqual(back, claims) {
		t.Fatalf("claims read back = %+v %v, want %+v", back, err, claims)
	}
	// 1 is parked and 2 is claimed, so 3 is the lowest free number; 4 is claimed too.
	if k, err := freeParkedNumber(dir); err != nil || k != 3 {
		t.Fatalf("free number = %d %v, want 3", k, err)
	}
	if err := addParked(dir, workspaces.ParkedGroup{ID: parkedTestID(3), Number: 3, Parked: at}); err != nil {
		t.Fatal(err)
	}
	if k, err := freeParkedNumber(dir); err != nil || k != 5 {
		t.Fatalf("free number = %d %v, want 5, past the claimed 4", k, err)
	}
	// Three parked and two claimed still leave a number: the next one past them all.
	if err := addParked(dir, workspaces.ParkedGroup{ID: parkedTestID(5), Number: 5, Parked: at}); err != nil {
		t.Fatal(err)
	}
	if k, err := freeParkedNumber(dir); err != nil || k != 6 {
		t.Fatalf("free number with three parked and two claimed = %d %v, want 6", k, err)
	}
	// A claims file nobody can read hands out no number.
	if err := os.WriteFile(filepath.Join(dir, workspaces.ParkedClaimsFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := freeParkedNumber(dir); err == nil {
		t.Fatal("a free number came from an unreadable claims file")
	}
}
