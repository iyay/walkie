import CoreGraphics

// Presses Return in one app only, by its process id. The key goes straight to that process,
// so it never lands in whatever app the user has in front.
// Usage: post-return <pid>
guard CommandLine.arguments.count == 2, let pid = pid_t(CommandLine.arguments[1]) else {
  print("usage: post-return <pid>")
  exit(2)
}
let source = CGEventSource(stateID: .hidSystemState)
for keyDown in [true, false] {
  guard let event = CGEvent(keyboardEventSource: source, virtualKey: 36, keyDown: keyDown) else {
    exit(1)
  }
  event.postToPid(pid)
}
