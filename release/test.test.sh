#!/bin/sh
# Tests release/test.sh on a small made-up Go module, so no real suite runs. The module is
# named walkie and has two packages: internal/app, which test.sh splits over shards, and
# internal/other, which it runs with plain go test. Each case changes one file of the module,
# runs a copy of test.sh from another folder, and checks the exit status and the output.
#
# Usage:
#   sh walkie/release/test.test.sh
#
# This one uses the real go and jq of the machine, because the script's job is to drive them.
set -eu

here=$(cd "$(dirname "$0")" && pwd)

# The real path, so it reads the same as the paths the script prints.
t=$(cd "$(mktemp -d)" && pwd -P)
app=$t/walkie/meow/internal/app
other=$t/walkie/meow/internal/other
mkdir -p "$t/walkie/release" "$app" "$other" "$t/tmp"
# With no script to copy, every case below fails on the exit status. That is the red run.
cp "$here/test.sh" "$t/walkie/release/test.sh" 2>/dev/null || true
# The copy's allowlist also names one made-up slow test, so a case can check that a slow test
# the list names passes, while the same name in another package does not. Two spaces and a tab
# sit between its package and name, as a hand-typed line can have, and it must still match.
if [ -f "$t/walkie/release/test.sh" ]; then
  awk -v q="'" '{ print } $0 == "slow_allowlist=" q { print "walkie/internal/app  \tTestAllowed" }' \
    "$here/test.sh" > "$t/walkie/release/test.sh.new"
  mv "$t/walkie/release/test.sh.new" "$t/walkie/release/test.sh"
fi

printf 'module walkie\n\ngo 1.21\n' > "$t/walkie/meow/go.mod"

# Every test of the module calls note_run. The log tells which process ran which test, and
# whether the test binary was built with -race.
for pkg in app other; do
  dir=$t/walkie/meow/internal/$pkg
  cat > "$dir/note_test.go" <<EOF
package $pkg

import (
	"fmt"
	"os"
	"testing"
)

func noteRun(t *testing.T) {
	t.Helper()
	f, err := os.OpenFile("run-log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %d race=%v\n", t.Name(), os.Getpid(), raceOn)
}

func TestEnvIsClean(t *testing.T) {
	noteRun(t)
	if os.Getenv("GATE_TEST_LEAK") != "" {
		t.Fatal("a variable of the caller reached the test")
	}
	if os.Getenv("TMPDIR") != "/tmp" {
		t.Fatalf("TMPDIR is %q, want /tmp", os.Getenv("TMPDIR"))
	}
}
EOF
  printf '//go:build race\n\npackage %s\n\nconst raceOn = true\n' "$pkg" > "$dir/race_on_test.go"
  printf '//go:build !race\n\npackage %s\n\nconst raceOn = false\n' "$pkg" > "$dir/race_off_test.go"
done

cat > "$other/other_test.go" <<'EOF'
package other

import "testing"

func TestOther(t *testing.T) { noteRun(t) }
EOF

# Six tests, so every shard gets one at least when there are up to four. The benchmark never
# runs without -test.bench: it must not count as a test that has no result.
cat > "$app/app_test.go" <<'EOF'
package app

import "testing"

func TestAlpha(t *testing.T)   { noteRun(t) }
func TestBravo(t *testing.T)   { noteRun(t) }
func TestCharlie(t *testing.T) { noteRun(t) }
func TestDelta(t *testing.T)   { noteRun(t) }
func TestEcho(t *testing.T)    { noteRun(t) }

func BenchmarkNothing(b *testing.B) {}
EOF

cleanup() {
  # The module holds go files and logs, so the folder goes as a whole.
  rm -rf "$t"
}

count=0
ok() {
  count=$((count + 1))
  echo "ok $count - $1"
}
not_ok() {
  echo "not ok - $1" >&2
  echo "--- test.sh output" >&2
  cat "$t/out" >&2 || true
  echo "the test folder is left at $t" >&2
  exit 1
}

# run_script starts the copy of test.sh from a folder that is not its own, with a variable
# of the caller that must not reach the tests. Its temp files go under $t/tmp.
run_script() {
  rm -f "$app/run-log" "$other/run-log"
  set +e
  (cd "$t" && TMPDIR="$t/tmp" GATE_TEST_LEAK=yes sh "$t/walkie/release/test.sh" "$@") > "$t/out" 2>&1
  status=$?
  set -e
}

# kept_dir prints the folder the script says holds the JSON, and fails when it says none.
kept_dir() {
  dir=$(sed -n 's/.*the JSON of every run is in //p' "$t/out" | head -n 1)
  [ -n "$dir" ] || not_ok "$1: no line names the folder of the JSON"
  [ -d "$dir" ] || not_ok "$1: $dir is not a folder"
  ls "$dir"/*.json > /dev/null 2>&1 || not_ok "$1: $dir holds no JSON"
  case "$dir" in
    "$t"/tmp/*) ;;
    *) not_ok "$1: $dir is not under the caller's TMPDIR" ;;
  esac
}

# 1. Every test passes. Each app test runs once, in as many processes as the machine has
# CPUs up to four, and the run leaves no folder behind.
cpus=$(getconf _NPROCESSORS_ONLN)
want_procs=$cpus
if [ "$want_procs" -gt 4 ]; then want_procs=4; fi
run_script
[ "$status" -eq 0 ] || not_ok "all pass: exit $status, want 0"
grep -q '^ok .*walkie/internal/app' "$t/out" || not_ok "all pass: no ok line for the app"
grep -q '^ok .*walkie/internal/other' "$t/out" || not_ok "all pass: no ok line for the other package"
ok "when every test passes the script exits 0 and prints one ok line per package"

want_names='TestAlpha
TestBravo
TestCharlie
TestDelta
TestEcho
TestEnvIsClean'
got_names=$(cut -d' ' -f1 "$app/run-log" | sort)
[ "$got_names" = "$want_names" ] || not_ok "each app test must run once, got: $got_names"
got_procs=$(cut -d' ' -f2 "$app/run-log" | sort -u | wc -l)
[ "$((got_procs))" -eq "$want_procs" ] || not_ok "the app tests ran in $((got_procs)) processes, want $want_procs"
ok "the shards run each app test exactly once, in one process per CPU up to four"

[ "$(cut -d' ' -f1 "$other/run-log" | sort | tr '\n' ' ')" = "TestEnvIsClean TestOther " ] || not_ok "the other package did not run its two tests"
[ -z "$(ls -A "$t/tmp")" ] || not_ok "the run left files under TMPDIR: $(ls -A "$t/tmp")"
ok "the tests get only HOME, PATH and TMPDIR=/tmp, and a passing run leaves no files behind"

[ "$(grep -c 'race=false' "$app/run-log")" -eq 6 ] || not_ok "no --race: an app test ran with the race detector"
ok "without --race no test binary has the race detector"

# 2. --race reaches the build of the app binary and the run of the other package.
run_script --race
[ "$status" -eq 0 ] || not_ok "--race all pass: exit $status, want 0"
[ "$(grep -c 'race=true' "$app/run-log")" -eq 6 ] || not_ok "--race: an app test ran without the race detector"
[ "$(grep -c 'race=true' "$other/run-log")" -eq 2 ] || not_ok "--race: the other package ran without the race detector"
ok "--race reaches the app binary and the other package"

# 3. A failing test in the other package fails the run, and its output is printed.
cat > "$other/broken_test.go" <<'EOF'
package other

import "testing"

func TestBroken(t *testing.T) { t.Fatal("other package broke") }
EOF
run_script
rm -f "$other/broken_test.go"
[ "$status" -ne 0 ] || not_ok "a failing test in the other package still exits 0"
grep -q 'other package broke' "$t/out" || not_ok "the output of the failed test is not printed"
grep -q '^FAIL .*walkie/internal/other' "$t/out" || not_ok "no FAIL line for the other package"
kept_dir "other package fails"
ok "a failing test in the other package fails the run, prints its output and the JSON folder"

# 4. A failing test in a shard does the same.
cat > "$app/broken_test.go" <<'EOF'
package app

import "testing"

func TestBroken(t *testing.T) { t.Fatal("a shard broke") }
EOF
run_script
rm -f "$app/broken_test.go"
[ "$status" -ne 0 ] || not_ok "a failing test in a shard still exits 0"
grep -q 'a shard broke' "$t/out" || not_ok "the output of the failed shard test is not printed"
grep -q '^FAIL .*walkie/internal/app' "$t/out" || not_ok "no FAIL line for the app"
kept_dir "a shard fails"
ok "a failing test in a shard fails the run, prints its output and the JSON folder"

# 5. A test with no pass, fail or skip event fails the run. Here the process of its shard
# ends with status 0 before it runs anything, so only the missing result gives it away.
cat > "$app/vanish_test.go" <<'EOF'
package app

import (
	"os"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	for _, a := range os.Args {
		if strings.Contains(a, "TestVanishes") {
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

func TestVanishes(t *testing.T) {}
EOF
run_script
rm -f "$app/vanish_test.go"
[ "$status" -ne 0 ] || not_ok "a shard that ended early with status 0 still passes"
grep -q 'TestVanishes' "$t/out" || not_ok "the output does not name the test with no result"
kept_dir "a test has no result"
ok "an app test with no result event fails the run and is named"

# 6. A test that calls os.Exit(0) must not pass in silence either.
cat > "$app/exits_test.go" <<'EOF'
package app

import (
	"os"
	"testing"
)

func TestLeaves(t *testing.T) { os.Exit(0) }
EOF
run_script
rm -f "$app/exits_test.go"
[ "$status" -ne 0 ] || not_ok "a test that calls os.Exit(0) still passes"
grep -q 'TestLeaves' "$t/out" || not_ok "the output does not name the test that called os.Exit(0)"
ok "a test that calls os.Exit(0) fails the run and is named"

# 7. A test file that does not compile fails the run, and the compiler's words are printed.
printf 'package app\n\nfunc (\n' > "$app/syntax_test.go"
run_script
rm -f "$app/syntax_test.go"
[ "$status" -ne 0 ] || not_ok "a compile error still exits 0"
grep -q 'syntax_test.go' "$t/out" || not_ok "the output does not show the compile error"
grep -q '^FAIL .*walkie/internal/app' "$t/out" || not_ok "no FAIL line for the app that did not compile"
ok "a compile error in the app fails the run and is printed"

# 8. A test binary that dies before it lists its tests runs no app test, so the run fails
# and shows what the binary printed.
cat > "$app/init_test.go" <<'EOF2'
package app

func init() { panic("boom in init") }
EOF2
run_script
rm -f "$app/init_test.go"
[ "$status" -ne 0 ] || not_ok "an app binary that panics in init still exits 0"
grep -q 'boom in init' "$t/out" || not_ok "the output of the dead app binary is not printed"
grep -q '^FAIL .*walkie/internal/app' "$t/out" || not_ok "no FAIL line for the app whose list could not be read"
ok "an app test binary that cannot list its tests fails the run and shows its output"

# 9. A TestMain that returns before m.Run exits 0 and lists no test, so a run would pass with
# no app test run at all. That must fail, and the line must say the list was empty.
cat > "$app/empty_test.go" <<'EOF2'
package app

import "testing"

func TestMain(m *testing.M) {}

func TestSilent(t *testing.T) {}
EOF2
run_script
rm -f "$app/empty_test.go"
[ "$status" -ne 0 ] || not_ok "an app binary that lists no test still exits 0"
grep -q '^FAIL walkie/internal/app: .*lists no test' "$t/out" || not_ok "no FAIL line says the app lists no test"
kept_dir "an empty test list"
ok "an app test binary that lists no test fails the run with a clear line"

# 10. A TestMain that calls log.Fatal before m.Run ends the binary with status 1 when it
# lists its tests, and the run fails with that status named.
cat > "$app/fatal_test.go" <<'EOF2'
package app

import (
	"log"
	"testing"
)

func TestMain(m *testing.M) {
	log.Fatal("setup failed")
}

func TestNever(t *testing.T) {}
EOF2
run_script
rm -f "$app/fatal_test.go"
[ "$status" -ne 0 ] || not_ok "an app binary that calls log.Fatal in TestMain still exits 0"
grep -q 'setup failed' "$t/out" || not_ok "the log.Fatal text of the dead app binary is not printed"
grep -q '^FAIL walkie/internal/app: the test binary exited with status 1 when it listed its tests' "$t/out" || not_ok "no FAIL line names the status of the dead app binary"
ok "an app TestMain that calls log.Fatal fails the run with its status and its text"

# 11. A package list that cannot be read must not skip the other packages in silence. The
# broken test shows they would fail if they ran.
mkdir -p "$t/walkie/meow/internal/third"
printf 'package third\n' > "$t/walkie/meow/internal/third/a.go"
printf 'package fourth\n' > "$t/walkie/meow/internal/third/b.go"
cat > "$other/broken_test.go" <<'EOF2'
package other

import "testing"

func TestBroken(t *testing.T) { t.Fatal("other package broke") }
EOF2
run_script
rm -f "$other/broken_test.go"
rm -rf "$t/walkie/meow/internal/third"
[ "$status" -ne 0 ] || not_ok "a package list that fails still exits 0"
grep -q 'found packages' "$t/out" || not_ok "the error of go list is not printed"
grep -q '^FAIL go list ./... exited' "$t/out" || not_ok "no FAIL line says go list failed"
ok "a package list that cannot be read fails the run and shows the error"

# 12. A compile error in a package that is not the app prints the compiler's words.
printf 'package other\n\nvar x int = "not an int"\n' > "$other/typo_test.go"
run_script
rm -f "$other/typo_test.go"
[ "$status" -ne 0 ] || not_ok "a compile error in the other package still exits 0"
grep -q 'cannot use' "$t/out" || not_ok "the compiler text of the other package is not printed"
ok "a compile error in the other package prints the compiler text"

# 13. A failed run keeps the JSON and the name lists, but not the big test binary.
printf 'package app\n\nimport "testing"\n\nfunc TestBroken(t *testing.T) { t.Fatal("a shard broke") }\n' > "$app/broken_test.go"
run_script
rm -f "$app/broken_test.go"
kept_dir "a failed run keeps files"
[ ! -e "$dir/app.test" ] || not_ok "the failed run kept the test binary"
[ -e "$dir/app.names" ] || not_ok "the failed run dropped the name list"
ok "a failed run keeps the JSON and the name lists, and not the test binary"

# 14. A flag the script does not know is refused before any test runs.
run_script --bogus
[ "$status" -eq 2 ] || not_ok "an unknown flag: exit $status, want 2"
grep -q 'usage' "$t/out" || not_ok "an unknown flag gets no usage line"
[ ! -e "$app/run-log" ] || not_ok "an unknown flag still ran tests"
ok "an unknown flag is refused with a usage line"

# 15. A test binary must start the way go test starts it: SIGINT and SIGQUIT are at their
# default handling. A shell that runs a background job, or test2json run on a command, leaves
# them ignored, and then a test that checks how its child dies by SIGINT fails.
cat > "$app/signals_test.go" <<'EOF2'
package app

import (
	"os/signal"
	"syscall"
	"testing"
)

func TestSignalsAreDefault(t *testing.T) {
	if signal.Ignored(syscall.SIGINT) {
		t.Fatal("SIGINT is ignored in the test binary")
	}
	if signal.Ignored(syscall.SIGQUIT) {
		t.Fatal("SIGQUIT is ignored in the test binary")
	}
}
EOF2
run_script
rm -f "$app/signals_test.go"
[ "$status" -eq 0 ] || not_ok "signals: exit $status, want 0, so a shard started with SIGINT or SIGQUIT ignored (run this file in the foreground, a background job hands those signals down ignored)"
ok "every shard starts with SIGINT and SIGQUIT at their default handling"

# 16. Only a passing leaf test over 2 s fails the run. A parent is slow when its subtests add
# up past 2 s, and that is fine while each of them is fast. A slow test the allowlist names
# passes too.
cat > "$app/slow_ok_test.go" <<'EOF2'
package app

import (
	"testing"
	"time"
)

// Just over the 2 s limit of test.sh.
const slowSleep = 2100 * time.Millisecond

func TestSlowParent(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) { time.Sleep(slowSleep / 2) })
	}
}

func TestAllowed(t *testing.T) { time.Sleep(slowSleep) }
EOF2
run_script
[ "$status" -eq 0 ] || not_ok "a slow parent of fast subtests and an allowed slow test: exit $status, want 0"
! grep -q 'slow test:' "$t/out" || not_ok "a slow parent or an allowed slow test was called slow"
ok "a slow parent of fast subtests and a slow test the allowlist names pass"

# 17. A slow leaf with no subtests, a slow subtest, and a slow test whose name the allowlist
# holds only for another package each fail the run. One line names it, with the time of its
# first run and of its three runs alone.
cat > "$app/slow_bad_test.go" <<'EOF2'
package app

import (
	"testing"
	"time"
)

func TestSlowLeaf(t *testing.T) { time.Sleep(slowSleep) }

func TestSlowSub(t *testing.T) {
	t.Run("inner", func(t *testing.T) { time.Sleep(slowSleep) })
}
EOF2
cat > "$other/slow_test.go" <<'EOF2'
package other

import (
	"testing"
	"time"
)

func TestAllowed(t *testing.T) { time.Sleep(2100 * time.Millisecond) }
EOF2
run_script
rm -f "$app/slow_bad_test.go" "$other/slow_test.go"
[ "$status" -ne 0 ] || not_ok "slow leaf tests still exit 0"
for name in 'walkie/internal/app TestSlowLeaf' 'walkie/internal/app TestSlowSub/inner' 'walkie/internal/other TestAllowed'; do
  grep -q "^slow test: $name [0-9.]*s, alone [0-9.]*s [0-9.]*s [0-9.]*s\$" "$t/out" ||
    not_ok "no slow test line with three runs alone for $name"
done
for name in 'walkie/internal/app TestAllowed' 'walkie/internal/app TestSlowParent' 'walkie/internal/app TestSlowSub'; do
  ! grep -q "^slow test: $name " "$t/out" || not_ok "$name was called slow"
done
kept_dir "slow leaf tests"
ok "a slow leaf, a slow subtest and an allowed name in another package fail the run and are named"

# 18. A slow test that fails is a failure, and is not called slow as well.
cat > "$app/slow_fail_test.go" <<'EOF2'
package app

import (
	"testing"
	"time"
)

func TestSlowFail(t *testing.T) {
	time.Sleep(slowSleep)
	t.Fatal("slow and broken")
}
EOF2
run_script
rm -f "$app/slow_fail_test.go" "$app/slow_ok_test.go"
[ "$status" -ne 0 ] || not_ok "a slow failing test still exits 0"
grep -q 'slow and broken' "$t/out" || not_ok "the output of the slow failing test is not printed"
! grep -q 'slow test:' "$t/out" || not_ok "a failing test was also called slow"
ok "a slow test that fails is reported as a failure, not as slow"

# 19. A test that is slow only on its first run, as under load, runs again alone and passes.
# One that is slow on its first run alone too, as on a machine that is still busy, passes on
# the next one. The subtest name holds a space and regular expression characters, so the run
# alone must match it exactly.
for pkg in app other; do
  cat > "$t/walkie/meow/internal/$pkg/load_once_test.go" <<EOF2
package $pkg

import (
	"os"
	"testing"
	"time"
)

// sleepFirst is slow on its first runs only. The marker file holds one byte for each run.
func sleepFirst(t *testing.T, marker string, slowRuns int) {
	runs, _ := os.ReadFile(marker)
	if err := os.WriteFile(marker, append(runs, 'x'), 0o644); err != nil {
		t.Fatal(err)
	}
	if len(runs) < slowRuns {
		time.Sleep(2100 * time.Millisecond)
	}
}

func TestLoadOnce(t *testing.T)  { sleepFirst(t, "once-leaf", 1) }
func TestLoadTwice(t *testing.T) { sleepFirst(t, "twice-leaf", 2) }

func TestLoadOnceSub(t *testing.T) {
	t.Run("under load (1+1)", func(t *testing.T) { sleepFirst(t, "once-sub", 1) })
}
EOF2
done
run_script
for pkg in app other; do
  dir=$t/walkie/meow/internal/$pkg
  rm -f "$dir/load_once_test.go" "$dir/once-leaf" "$dir/once-sub" "$dir/twice-leaf"
done
[ "$status" -eq 0 ] || not_ok "tests slow only under load: exit $status, want 0"
! grep -q 'slow test:' "$t/out" || not_ok "a test that is fast alone was called slow"
for name in 'walkie/internal/app TestLoadOnce' 'walkie/internal/app TestLoadOnceSub/under_load_(1+1)' 'walkie/internal/other TestLoadOnce' 'walkie/internal/other TestLoadOnceSub/under_load_(1+1)'; do
  grep -qF "slow under load: $name " "$t/out" || not_ok "no slow under load line for $name"
done
for pkg in app other; do
  grep -q "^slow under load: walkie/internal/$pkg TestLoadTwice [0-9.]*s, alone [0-9.]*s [0-9.]*s\$" "$t/out" ||
    not_ok "no slow under load line with two runs alone for TestLoadTwice in $pkg"
done
ok "a test slow only under load passes on its first fast run alone, and is named"

# 20. A slow test whose run alone fails stays slow, whatever time that run shows, and fails the
# run. It gets no other run alone: one that passes would hide a test that fails now and then.
# The same holds when the slow test itself passes in that run and only its parent fails.
cat > "$app/load_fail_test.go" <<'EOF2'
package app

import (
	"os"
	"testing"
	"time"
)

func TestSlowThenFail(t *testing.T) {
	noteRun(t)
	if _, err := os.Stat("once-fail"); err == nil {
		t.Fatal("fails when it runs again")
	}
	if err := os.WriteFile("once-fail", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2100 * time.Millisecond)
}
EOF2
for pkg in app other; do
  cat > "$t/walkie/meow/internal/$pkg/parent_fail_test.go" <<EOF2
package $pkg

import (
	"os"
	"strings"
	"testing"
	"time"
)

// The parent fails in its second run only, and the subtest is slow in the first two. So a
// third run would be fast and pass.
func TestParentFails(t *testing.T) {
	noteRun(t)
	log, err := os.ReadFile("run-log")
	if err != nil {
		t.Fatal(err)
	}
	run := strings.Count(string(log), t.Name()+" ")
	t.Run("inner", func(t *testing.T) {
		if run < 3 {
			time.Sleep(2100 * time.Millisecond)
		}
	})
	if run == 2 {
		t.Fatal("the parent fails when it runs again")
	}
}
EOF2
done
run_script
rm -f "$app/load_fail_test.go" "$app/once-fail" "$app/parent_fail_test.go" "$other/parent_fail_test.go"
[ "$status" -ne 0 ] || not_ok "a slow test that fails alone still exits 0"
grep -q '^slow test: walkie/internal/app TestSlowThenFail [0-9.]*s, alone no pass$' "$t/out" || not_ok "no slow test line for TestSlowThenFail that says its run alone did not pass"
! grep -q 'slow under load: walkie/internal/app TestSlowThenFail' "$t/out" || not_ok "a test that failed alone was called fast alone"
[ "$(grep -c '^TestSlowThenFail ' "$app/run-log")" -eq 2 ] || not_ok "a test that failed alone was run again"
for pkg in app other; do
  grep -q "^slow test: walkie/internal/$pkg TestParentFails/inner [0-9.]*s, alone no pass\$" "$t/out" ||
    not_ok "a slow test of $pkg whose parent failed alone did not stay slow after that one run"
done
ok "a slow test whose run alone fails stays slow and fails the run"

cleanup
echo "all $count test.sh checks passed"
