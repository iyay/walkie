package app

import (
	"errors"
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

func TestParkedListTakesASixthAndHandsOutNumbers(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC)

	if list, err := parking.LoadParked(dir); err != nil || len(list) != 0 {
		t.Fatalf("a missing file must read as an empty list, got %v %v", list, err)
	}
	for i := 1; i <= 5; i++ {
		k, err := freeParkedNumber(dir)
		if err != nil || k != i {
			t.Fatalf("park %d: free number = %d %v, want %d", i, k, err, i)
		}
		if err := addParked(dir, workspaces.ParkedGroup{ID: parkedTestID(i), Number: k, Parked: at.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
	}
	// Five parked groups are no limit: the next number is 6 and a sixth group joins the list.
	if k, err := freeParkedNumber(dir); err != nil || k != 6 {
		t.Fatalf("free number with 5 parked = %d %v, want 6", k, err)
	}
	if err := addParked(dir, workspaces.ParkedGroup{ID: parkedTestID(6), Number: 6, Parked: at}); err != nil {
		t.Fatalf("a sixth add was refused: %v", err)
	}

	// The number of a removed group is the next one handed out, so names stay small.
	if err := removeParked(dir, parkedTestID(2)); err != nil {
		t.Fatal(err)
	}
	if k, err := freeParkedNumber(dir); err != nil || k != 2 {
		t.Fatalf("free number after removing 2 = %d %v, want 2", k, err)
	}
	if got := parkedGroupName(2); got != "walkie free 2" {
		t.Fatalf("name = %q", got)
	}

	// Every refusal leaves the list as it was.
	refusals := []struct {
		name string
		g    workspaces.ParkedGroup
		want error
	}{
		{"empty id", workspaces.ParkedGroup{ID: "", Number: 2, Parked: at}, parking.ErrParkedBadEntry},
		{"blank id", workspaces.ParkedGroup{ID: "  ", Number: 2, Parked: at}, parking.ErrParkedBadEntry},
		{"id with a line break", workspaces.ParkedGroup{ID: "a\nb@g.us", Number: 2, Parked: at}, parking.ErrParkedBadEntry},
		{"number zero", workspaces.ParkedGroup{ID: parkedTestID(7), Number: 0, Parked: at}, parking.ErrParkedBadEntry},
		{"negative number", workspaces.ParkedGroup{ID: parkedTestID(7), Number: -1, Parked: at}, parking.ErrParkedBadEntry},
		{"no park time", workspaces.ParkedGroup{ID: parkedTestID(7), Number: 2}, parking.ErrParkedBadEntry},
		{"same id twice", workspaces.ParkedGroup{ID: parkedTestID(1), Number: 2, Parked: at}, parking.ErrParkedTwice},
		{"number in use", workspaces.ParkedGroup{ID: parkedTestID(7), Number: 3, Parked: at}, parking.ErrParkedNumberUsed},
	}
	for _, r := range refusals {
		if err := addParked(dir, r.g); !errors.Is(err, r.want) {
			t.Fatalf("%s: err = %v, want %v", r.name, err, r.want)
		}
	}
	if list, _ := parking.LoadParked(dir); len(list) != 5 {
		t.Fatalf("refusals changed the list: %v", list)
	}

	// A reload from disk keeps every id, number and park time.
	if err := addParked(dir, workspaces.ParkedGroup{ID: parkedTestID(8), Number: 2, Parked: at}); err != nil {
		t.Fatal(err)
	}
	list, err := parking.LoadParked(dir)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]workspaces.ParkedGroup{}
	for _, g := range list {
		byID[g.ID] = g
	}
	if g := byID[parkedTestID(3)]; g.Number != 3 || !g.Parked.Equal(at.Add(3*time.Minute)) {
		t.Fatalf("entry 3 after reload = %+v", g)
	}
	if g := byID[parkedTestID(8)]; g.Number != 2 || !g.Parked.Equal(at) {
		t.Fatalf("entry 8 after reload = %+v", g)
	}
	if ok, err := parking.HasParked(dir, parkedTestID(8)); !ok || err != nil {
		t.Fatalf("has 8 = %v %v", ok, err)
	}
	if ok, err := parking.HasParked(dir, parkedTestID(2)); ok || err != nil {
		t.Fatalf("has removed 2 = %v %v", ok, err)
	}
	// Removing an id that is not there is not an error, so a retry is safe.
	if err := removeParked(dir, parkedTestID(2)); err != nil {
		t.Fatalf("remove twice: %v", err)
	}
}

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

// An entry the older code wrote has no community. It must still load, and a new entry keeps
// the community it was saved with.
func TestParkedListLoadsEntriesWithAndWithoutCommunity(t *testing.T) {
	dir := t.TempDir()
	body := `[{"id":"a@g.us","number":1,"parked":"2026-11-25T20:00:00Z"}]`
	if err := os.WriteFile(filepath.Join(dir, parking.ParkedGroupsFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := addParked(dir, workspaces.ParkedGroup{ID: "b@g.us", Number: 2, Parked: time.Now(), Community: "c@g.us"}); err != nil {
		t.Fatal(err)
	}
	list, err := parking.LoadParked(dir)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v %v", list, err)
	}
	if list[0].ID != "a@g.us" || list[0].Community != "" {
		t.Fatalf("old entry = %+v", list[0])
	}
	if list[1].ID != "b@g.us" || list[1].Community != "c@g.us" {
		t.Fatalf("new entry = %+v", list[1])
	}

	// A list of six good entries reads whole: how many groups are parked is no reason to fail.
	six := "["
	for i := 1; i <= 6; i++ {
		if i > 1 {
			six += ","
		}
		six += fmt.Sprintf(`{"id":"g%d@g.us","number":%d,"parked":"2026-11-25T20:00:00Z"}`, i, i)
	}
	six += "]"
	if err := os.WriteFile(filepath.Join(dir, parking.ParkedGroupsFile), []byte(six), 0o600); err != nil {
		t.Fatal(err)
	}
	if list, err := parking.LoadParked(dir); err != nil || len(list) != 6 {
		t.Fatalf("list of six = %d entries %v, want 6", len(list), err)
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

// A crash after the claim was written leaves the group in the list too. The claim owns it, so a
// take skips it and hands out the next oldest, or none.
func TestParkedListTakeSkipsAGroupThatIsAlsoClaimed(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC)
	for i := 1; i <= 2; i++ {
		if err := addParked(dir, workspaces.ParkedGroup{ID: parkedTestID(i), Number: i, Parked: at.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	oldest := workspaces.ParkedClaim{ParkedGroup: workspaces.ParkedGroup{ID: parkedTestID(1), Number: 1, Parked: at.Add(time.Minute)}, Claimed: at}
	if err := parking.SaveClaims(dir, []workspaces.ParkedClaim{oldest}); err != nil {
		t.Fatal(err)
	}
	claim, ok, err := claimOldestParked(dir, at.Add(time.Hour), "")
	if err != nil || !ok || claim.ID != parkedTestID(2) {
		t.Fatalf("take = %+v %v %v, want %s, the oldest one no claim holds", claim, ok, err, parkedTestID(2))
	}
	claims, err := workspaces.LoadClaims(dir)
	if err != nil || len(claims) != 2 {
		t.Fatalf("claims %+v %v, want both", claims, err)
	}
	// Only the claimed group is left in the list now, so nothing is free.
	if claim, ok, err := claimOldestParked(dir, at.Add(time.Hour), ""); err != nil || ok {
		t.Fatalf("take = %+v %v %v, want none", claim, ok, err)
	}
	if list, err := parking.LoadParked(dir); err != nil || len(list) != 1 || list[0].ID != parkedTestID(1) {
		t.Fatalf("parked list %+v %v, want the claimed group kept", list, err)
	}
}
