package wire

// MaxText is the longest text one send takes. A longer one, like a pasted log, goes as a file.
const MaxText = 4096

// MaxLine is the longest line walkie writes in its own notices, so each one reads at a glance.
const MaxLine = 120

// KindOrderVia marks a user's order that reached a session through another session.
const KindOrderVia = "ORDER-VIA"
