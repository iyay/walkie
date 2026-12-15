package parking

// ParkedKind is one of the only three kinds of message walkie may send into a parked group.
type ParkedKind int

const (
	// ParkedNoteKind is the note a group gets each time it joins the parked list.
	ParkedNoteKind ParkedKind = iota + 1
	// ParkedUnarchiveKind is the one line after a person takes a parked group out of Archived.
	ParkedUnarchiveKind
	// ParkedStartKind is the one answer to a /start typed in a parked group.
	ParkedStartKind
)
