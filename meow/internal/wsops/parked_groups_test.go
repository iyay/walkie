package wsops

import (
	"context"
	"errors"
	"testing"

	"go.mau.fi/whatsmeow"

	"walkie/internal/parking"
)

func TestRefreshParkedWritesOnlyAFullyKnownList(t *testing.T) {
	ctx := context.Background()

	// p1 moved to c9 and p2 is gone: p1 gets its new community and p2 leaves the list.
	dir := parkedState(t)
	wa := dirWA{facts: map[string]GroupFacts{"p1@g.us": {Parent: "c9@g.us"}}, factErr: map[string]error{"p2@g.us": &whatsmeow.IQError{Code: 404}}}
	if err := RefreshParked(ctx, wa, dir); err != nil {
		t.Fatal(err)
	}
	list, _ := parking.LoadParked(dir)
	if len(list) != 1 || list[0].ID != "p1@g.us" || list[0].Community != "c9@g.us" {
		t.Fatalf("parked %+v", list)
	}

	// One group that cannot be asked, and a connection that cannot ask, write nothing.
	for _, wa := range []dirWA{{factErr: map[string]error{"p2@g.us": errors.New("offline")}, facts: map[string]GroupFacts{"p1@g.us": {Parent: "c9@g.us"}}}} {
		dir = parkedState(t)
		if err := RefreshParked(ctx, wa, dir); err == nil {
			t.Fatal("a failed ask was not reported")
		}
		if list, _ := parking.LoadParked(dir); len(list) != 2 || list[0].Community != "" {
			t.Fatalf("parked after a failed ask %+v", list)
		}
	}
	dir = parkedState(t)
	if err := RefreshParked(ctx, bareWA{}, dir); err == nil || len(parkedIDs(t, dir)) != 2 {
		t.Fatalf("a connection that cannot ask: %v", err)
	}
}
