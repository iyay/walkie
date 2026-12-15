package app

import "walkie/internal/whatsapp"

// The fake every test hands to newServer must stay a whatsapp.Service, so a method added to
// the interface fails here first, next to the fake.
var _ whatsapp.Service = (*fakeWA)(nil)
