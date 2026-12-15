import Foundation
import Speech

// Prints what is said in one audio file, using the macOS Speech framework in Indonesian.
// release/build.sh builds it into the release, and `walkie transcribe` runs it on a .wav it made from a voice note.
// The first run makes macOS ask for Speech Recognition permission once.
// Exits 1 with a reason on stderr when permission is missing or recognition fails.
// Usage: walkie-transcribe <audio file>
//        walkie-transcribe --authorization-status   prints the Speech permission, asks nothing
//        walkie-transcribe --request-authorization  asks macOS for the permission once
//        walkie-transcribe --self-check             prints disclaimed when it runs as its own process
//        walkie-transcribe --self-check-hold        for tests: prints the child pid and waits

func fail(_ why: String) -> Never {
    FileHandle.standardError.write((why + "\n").data(using: .utf8)!)
    exit(1)
}

// macOS charges a permission to the app that started a process, here the terminal. The
// terminal has no Speech usage text, so macOS would kill this helper when it asks. So the
// helper starts itself again as its own responsible process, with its own usage text, and
// passes the child's output and exit code on.
let disclaimedMarker = "WALKIE_TRANSCRIBE_DISCLAIMED"

@_silgen_name("responsibility_spawnattrs_setdisclaim")
func responsibilitySpawnattrsSetdisclaim(_ attrs: UnsafeMutablePointer<posix_spawnattr_t?>, _ disclaim: Int32) -> Int32

func runDisclaimed() -> Never {
    guard let me = Bundle.main.executablePath else { fail("cannot find this helper's own path") }
    var attrs: posix_spawnattr_t? = nil
    posix_spawnattr_init(&attrs)
    defer { posix_spawnattr_destroy(&attrs) }
    if responsibilitySpawnattrsSetdisclaim(&attrs, 1) != 0 { fail("cannot start the helper as its own process") }
    var env = ProcessInfo.processInfo.environment
    env[disclaimedMarker] = "1"
    let argv: [UnsafeMutablePointer<CChar>?] = CommandLine.arguments.map { strdup($0) } + [nil]
    let envp: [UnsafeMutablePointer<CChar>?] = env.map { strdup("\($0.key)=\($0.value)") } + [nil]
    var pid: pid_t = 0
    let rc = posix_spawn(&pid, me, nil, &attrs, argv, envp)
    if rc != 0 { fail("cannot start the helper as its own process: \(String(cString: strerror(rc)))") }
    var status: Int32 = 0
    while waitpid(pid, &status, 0) < 0 {
        if errno != EINTR { fail("lost the helper's own process") }
    }
    // The low seven bits hold the signal that killed the child, as a shell reports it.
    let signal = status & 0x7f
    if signal != 0 { exit(128 + signal) }
    exit((status >> 8) & 0xff)
}

if ProcessInfo.processInfo.environment[disclaimedMarker] == nil { runDisclaimed() }

// walkie stops the helper with SIGKILL, which the parent cannot pass on. So the child watches
// its parent and ends with it, and a stuck recognition or prompt never outlives the call.
let parentPid = getppid()
if parentPid == 1 { exit(1) }
let parentWatch = DispatchSource.makeProcessSource(identifier: parentPid, eventMask: .exit, queue: .global())
parentWatch.setEventHandler { exit(1) }
parentWatch.resume()

guard CommandLine.arguments.count == 2 else { fail("usage: walkie-transcribe.swift <audio file>") }
if CommandLine.arguments[1] == "--self-check-hold" {
    // For the test only: say who the child is, then wait until the parent ends.
    print(getpid())
    fflush(stdout)
    while true { sleep(60) }
}
if CommandLine.arguments[1] == "--self-check" {
    // Only the restarted child has the marker, so this proves the restart happened.
    guard ProcessInfo.processInfo.environment[disclaimedMarker] != nil else { fail("not disclaimed") }
    print("disclaimed")
    exit(0)
}
func authorizationName(_ status: SFSpeechRecognizerAuthorizationStatus) -> String {
    switch status {
    case .authorized: return "authorized"
    case .denied: return "denied"
    case .restricted: return "restricted"
    case .notDetermined: return "not-determined"
    @unknown default: return "unknown"
    }
}
if CommandLine.arguments[1] == "--authorization-status" {
    print(authorizationName(SFSpeechRecognizer.authorizationStatus()))
    exit(0)
}
let url = URL(fileURLWithPath: CommandLine.arguments[1])
// A missing file is refused before any permission is asked, so a bad call never prompts.
if CommandLine.arguments[1] != "--request-authorization" && !FileManager.default.fileExists(atPath: url.path) {
    fail("the audio file is missing")
}

// Permission comes back on another thread, so wait for it here.
let asked = DispatchSemaphore(value: 0)
var status = SFSpeechRecognizerAuthorizationStatus.notDetermined
SFSpeechRecognizer.requestAuthorization { s in
    status = s
    asked.signal()
}
asked.wait()
if CommandLine.arguments[1] == "--request-authorization" {
    print(authorizationName(status))
    exit(0)
}
guard status == .authorized else { fail("speech recognition is not allowed (System Settings > Privacy > Speech Recognition)") }

guard let recognizer = SFSpeechRecognizer(locale: Locale(identifier: "id-ID")), recognizer.isAvailable else {
    fail("speech recognition for id-ID is not available")
}
let request = SFSpeechURLRecognitionRequest(url: url)
request.shouldReportPartialResults = false

// The result also comes back on another thread. Keep the run loop going until it does.
var done = false
recognizer.recognitionTask(with: request) { result, error in
    if let error = error { fail("recognition failed: \(error.localizedDescription)") }
    guard let result = result, result.isFinal else { return }
    print(result.bestTranscription.formattedString)
    done = true
}
let deadline = Date().addingTimeInterval(120)
while !done && Date() < deadline {
    RunLoop.current.run(until: Date().addingTimeInterval(0.1))
}
if !done { fail("recognition timed out") }
