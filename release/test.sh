#!/bin/sh
# Runs every Go test of meow. The tests of internal/app are most of the time, so they are
# split over a few processes of one compiled test binary. Every other package runs first,
# alone, with plain go test.
#
# Usage:
#   sh walkie/release/test.sh [--race]
#
# --race turns on the race detector for every build and every run below.
#
# walkie lives in two places: as the folder walkie/ of the private repo, and as the root of
# the public repo. The script finds its folders from its own path, so it runs the same in
# both. It needs go and jq, the same programs gate.sh needs.
#
# It prints one ok or FAIL line per package, and the output of each failed test. It exits 0
# only when every package passed, every test of internal/app has a result, and no passing
# leaf test ran over 2 s unless the allowlist below names it or one of up to three runs alone
# passed within 2 s. The JSON of every run is kept in a temp folder, and its path is printed
# when the run fails.
set -eu

# The app package, as the go command names it.
app=walkie/internal/app

# The most processes the app tests run in. More would fight over the disk and the CPUs
# without a gain, and the race detector uses a lot of memory in each one.
max_shards=4

# The time one test binary may run. A shard that hangs ends here with a stack, and fails.
shard_timeout=15m

# A passing leaf test that runs longer than this many seconds fails the run, unless one of up
# to three runs alone passes within them. One slow test hides well in a big package, and every
# slow one makes each run of the suite slower.
slow_limit=2

# The tests that do heavy work on purpose, so the limit above skips them. One line each, the
# package and the leaf name exactly as go test prints them, under a line that says why.
slow_allowlist='
# Reads every doc of the repo to check that none holds personal data.
walkie/internal/cmdline TestDocsHoldNoPersonalData
# Builds the release archives with real go builds.
walkie/internal/releases TestReleasePackaging
# Builds a release binary with both feedback values.
walkie/internal/releases TestReleaseBuildsFeedbackOnlyWhenBothValuesAreSet/both
# Builds a release binary with only the feedback endpoint.
walkie/internal/releases TestReleaseBuildsFeedbackOnlyWhenBothValuesAreSet/endpoint_only
# Builds a release binary with only the feedback token.
walkie/internal/releases TestReleaseBuildsFeedbackOnlyWhenBothValuesAreSet/token_only
# Builds a release binary with no feedback value.
walkie/internal/releases TestReleaseBuildsFeedbackOnlyWhenBothValuesAreSet/neither
# Many writers save the delivery state at once, to catch a race.
walkie/internal/chatgroups TestStateWritersRaceSafely/delivery.Store.Save
# Many writers save the group creation state at once, to catch a race.
walkie/internal/chatgroups TestStateWritersRaceSafely/CreationStore.Save
# Runs the test binary four times as a stand-in walkie.
walkie/internal/app TestUpdateCommandRefreshesTheIntegrations
# Builds the speech helper twice with swiftc and signs it with codesign, on macOS only.
walkie/internal/app TestSpeechHelperHasAFixedIdentity
# Builds the speech helper with swiftc and signs it with codesign, on macOS only.
walkie/internal/app TestSpeechHelperRunsAsItsOwnProcess
# Builds the speech helper with swiftc and signs it with codesign, on macOS only.
walkie/internal/app TestSpeechHelperChildEndsWithParent
# Waits 3 s, so a late second unread mark (the old bug marked again after 2 s) would show.
walkie/internal/app TestMarkUnreadReadStateStaysRead
# Saves 200 items to the outbox on disk, its cap, to check the next one is refused.
walkie/internal/delivery TestOutboxRefusesThe201stItem
'

usage() {
  echo "usage: sh release/test.sh [--race]" >&2
  exit 2
}

race=
case $# in
  0) ;;
  1)
    [ "$1" = --race ] || usage
    race=-race
    ;;
  *) usage ;;
esac

walkie=$(cd "$(dirname "$0")/.." && pwd -P)
meow=$walkie/meow

for program in go jq; do
  command -v "$program" >/dev/null 2>&1 || { echo "test.sh: $program is missing" >&2; exit 1; }
done
: "${HOME:?is not set, so the tests have no home folder}"

# A live agent session leaks its own variables into the tests, and some tests then fail. So
# every go command gets only the three variables the tests need. Their temp folder is /tmp
# and not the caller's: the temp folder of a Mac is so long that a test socket in it passes
# the length the system allows.
clean() { env -i HOME="$HOME" PATH="$PATH" TMPDIR=/tmp "$@"; }

# The folder is the script's own. A failed run keeps it, so the JSON can be read.
work=$(mktemp -d "${TMPDIR:-/tmp}/walkie-test.XXXXXX")

cd "$meow"

# The shard count is the number of CPUs, with a cap.
shards=$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 1)
case $shards in
  '' | *[!0-9]* | 0) shards=1 ;;
esac
if [ "$shards" -gt "$max_shards" ]; then shards=$max_shards; fi

# 1. Every other package, first and alone, so it never competes with the shards for CPU.
# -count=1 because the app shards are never cached either, and a land wants a fresh run.
# The list goes to a file first, so a go list that fails cannot be taken for a short list.
list_status=0
clean go list ./... > "$work/packages.txt" 2> "$work/packages.err" || list_status=$?
others=
if [ "$list_status" -eq 0 ]; then
  others=$(awk -v app="$app" '$0 != app' "$work/packages.txt")
fi
other_status=0
if [ -n "$others" ]; then
  # shellcheck disable=SC2086
  clean go test -json -count=1 $race -timeout 15m $others > "$work/other.json" || other_status=$?
fi

# 2. The app is compiled once. Its test names are the list the shards must cover, so a
# benchmark, which never runs without -test.bench, is left out. A binary that dies before it
# prints its list, such as one with a panic in init, runs no test, so its status is kept.
: > "$work/app.names"
build_status=0
names_status=0
# shellcheck disable=SC2086
clean go test -c $race -o "$work/app.test" ./internal/app/ || build_status=$?
if [ "$build_status" -eq 0 ] && [ -x "$work/app.test" ]; then
  (cd internal/app && clean "$work/app.test" -test.list .) > "$work/app.list" 2> "$work/app.list.err" || names_status=$?
  grep '^Test' "$work/app.list" > "$work/app.names" || true
fi

# 3. The names are dealt round-robin, so the long tests that sit together in one file land
# in different shards.
awk -v n="$shards" -v dir="$work" '
  { i = (NR - 1) % n; names[i] = names[i] (names[i] == "" ? "" : "|") $0 }
  END { for (i = 0; i < n; i++) if (names[i] != "") print "^(" names[i] ")$" > (dir "/shard-" i ".pattern") }
' "$work/app.names"

# 4. The shards run at the same time, each from the package folder, the way go test runs a
# test binary. -test.v=test2json makes a passing test print an event too, so a test that
# never ran can be told from one that passed. The binary writes its own stdout and stderr into
# test2json, and its exit status goes to the status file of the shard.
# xargs starts the shards and not a shell job with &: a shell starts a background job with
# SIGINT and SIGQUIT ignored, and the test binary and its children would keep that. go test
# starts them with default handling, and some tests check it. test2json is not given the
# binary to run for the same reason: it ignores those signals before it starts a command.
# Paths go in as arguments of sh -c, so no path is read as shell text.
started=$(date +%s)
xargs_status=0
find "$work" -name 'shard-*.pattern' -print0 | xargs -0 -P "$shards" -I @shard@ sh -c '
  pattern=$1
  id=${pattern##*/}
  id=${id%.pattern}
  dir=${pattern%/*}
  cd "$5"
  {
    env -i HOME="$HOME" PATH="$PATH" TMPDIR=/tmp "$2" -test.v=test2json -test.paniconexit0 \
      -test.timeout="$4" -test.run "$(cat "$pattern")"
    echo $? > "$dir/$id.status"
  } 2>&1 | env -i HOME="$HOME" PATH="$PATH" TMPDIR=/tmp go tool test2json -t -p "$3" > "$dir/$id.json" 2> "$dir/$id.err"
' sh @shard@ "$work/app.test" "$app" "$shard_timeout" "$meow/internal/app" || xargs_status=$?
wall=$(($(date +%s) - started))

# 5. One read of all the JSON. A package fails when it has no result, a failed result, a
# failed test (a panic fails a test and leaves no result of its own), or, for the app, a test
# name with no pass, fail or skip event. Its failed tests print their output;
# a package that failed with no failed test prints its own output, and the output of its
# build when the build failed, like a compile error.
# halt_error ends the run with status 1 after every line is printed.
# shellcheck disable=SC2016
report='
def finished: .Action == "pass" or .Action == "fail" or .Action == "skip";
def text($p; $test): [ $p[] | select(.Action == "output" and .Test == $test) | .Output ] | join("");
def trim: sub("\n+$"; "");

($names | split("\n") | map(select(. != ""))) as $want
| [ .[] | select(.Action == "build-output") ] as $builds
| map(select(.Package != null)) as $events
| ([ $events[] | select(.Package == $app and .Test != null and finished) | .Test ] | unique) as $seen
| ($want - $seen) as $missing
| [ $events | group_by(.Package)[]
    | . as $p
    | $p[0].Package as $pkg
    | [ $p[] | select(.Test == null and finished) ] as $res
    | ([ $p[] | select(.Test != null and .Action == "fail") | .Test ] | unique) as $bad
    | (if $pkg == $app then $missing else [] end) as $lost
    | (($res | length) == 0 or ($res | any(.Action == "fail")) or ($bad | length) > 0 or ($lost | length) > 0) as $failed
    | (if $pkg == $app then $wall else ($res | map(.Elapsed // 0) | max // 0 | . * 10 | round / 10) end) as $secs
    | { failed: $failed,
        text: (
          if $failed then
            ([ "FAIL \($pkg)  \($secs)s" ]
             + (if ($bad | length) > 0 then [ $bad | map(text($p; .) | trim) | .[] ]
                else [ text($p; null) | trim ] end)
             + ([ $res[] | .FailedBuild // empty ] | unique
                | map(. as $fb | [ $builds[] | select(.ImportPath == $fb) | .Output ] | join("") | trim))
             + [ $lost[] | "FAIL \($pkg): no pass, fail or skip event for \(.)" ])
            | map(select(. != "")) | join("\n")
          elif ($res | all(.Action == "skip")) then "?    \($pkg)  [no test files]"
          else "ok   \($pkg)  \($secs)s" end) } ]
| (.[] | .text), (if any(.[]; .failed) then ("" | halt_error(1)) else empty end)
'
failed=0
jq -rs --rawfile names "$work/app.names" --arg app "$app" --argjson wall "$wall" "$report" "$work"/*.json || failed=1

# 6. A passing leaf test over the limit is slow, unless the allowlist names it. A leaf
# is a test whose name no other test name of its package extends with /, so a parent that is
# slow only because its subtests add up is left alone. A failed test is a failure already,
# so only passing tests are read. Each line holds the package, the name, the time and the
# -run pattern that matches only that name, split by tabs: a test name never holds a tab.
# shellcheck disable=SC2016
slow_report='
($allow | split("\n") | map(gsub("^\\s+|\\s+$"; "") | gsub("\\s+"; " ")) | map(select(. != "" and (startswith("#") | not)))) as $allowed
| [ .[] | select(.Package != null and .Test != null) ] | group_by(.Package)[]
| ([ .[].Test ] | unique) as $names
| .[] | select(.Action == "pass" and (.Elapsed // 0) > $limit)
| select(.Test as $n | $names | any(startswith($n + "/")) | not)
| "\(.Package) \(.Test)" as $key
| select(any($allowed[]; . == $key) | not)
| (.Test | split("/") | map("^" + gsub("(?<c>[\\\\.+*?()|\\[\\]{}^$])"; "\\\(.c)") + "$") | join("/")) as $pattern
| [ .Package, .Test, (.Elapsed | tostring), $pattern ] | join("\t")
'
slow=$(jq -rs --arg allow "$slow_allowlist" --argjson limit "$slow_limit" "$slow_report" "$work"/*.json) || failed=1

# 7. A busy machine makes fast tests slow, most of all with four shards and the race detector
# on a CI runner, and it can stay busy for seconds after the shards are done. So each slow
# test runs again alone, up to three times, and passes on its first run within the limit. A
# run that fails, or that cannot be timed, keeps it slow and is its last one: a later run that
# passes would hide a test that fails now and then. An app test runs in the binary the shards
# ran, the way they ran it. The JSON of these runs sits in its own folder, out of the reads
# above.

# time_alone runs one test by itself and prints how long the test took. It fails when the run
# fails, which the pass event of the test cannot tell: its parent can fail after it, or the
# process can end badly.
# usage: time_alone <package> <test> <-run pattern> <file for the JSON>
time_alone() {
  if [ "$1" = "$app" ]; then
    # The pipe hides how the binary ended, so a run that passed leaves a file.
    (cd internal/app && { clean "$work/app.test" -test.v=test2json -test.paniconexit0 \
      -test.timeout="$shard_timeout" -test.run "$3" 2>&1 && : > "$4.passed"; } |
      clean go tool test2json -t -p "$app") > "$4" 2>&1 || return 1
    [ -e "$4.passed" ] || return 1
  else
    # shellcheck disable=SC2086
    clean go test -json -count=1 $race -timeout 15m -run "$3" "$1" > "$4" 2>&1 || return 1
  fi
  jq -rRn --arg pkg "$1" --arg name "$2" \
    '[ inputs | fromjson? | select(.Package == $pkg and .Test == $name and .Action == "pass") | .Elapsed ] | .[0] // empty' "$4"
}

tab=$(printf '\t')
still_slow=
if [ -n "$slow" ]; then
  mkdir "$work/alone"
  i=0
  while IFS=$tab read -r pkg name first pattern; do
    i=$((i + 1))
    fast=
    times=
    for try in 1 2 3; do
      alone=$(time_alone "$pkg" "$name" "$pattern" "$work/alone/$i-$try.json" < /dev/null) || alone=
      if [ -z "$alone" ]; then
        times="$times no pass"
        break
      fi
      times="$times ${alone}s"
      if jq -en --argjson alone "$alone" --argjson limit "$slow_limit" '$alone <= $limit' > /dev/null; then
        fast=yes
        break
      fi
    done
    if [ -n "$fast" ]; then
      printf 'slow under load: %s %s %ss, alone%s\n' "$pkg" "$name" "$first" "$times"
    else
      still_slow="${still_slow}slow test: $pkg $name ${first}s, alone$times
"
    fi
  done <<EOF
$slow
EOF
fi
if [ -n "$still_slow" ]; then
  printf '%s' "$still_slow"
  echo "FAIL a passing test ran over ${slow_limit}s, and no run alone passed within ${slow_limit}s: make it faster, or add it with its reason to slow_allowlist in release/test.sh. A line that ends with \"no pass\" means that a run alone failed or could not be timed: fix that first"
  failed=1
fi

# The exit status of each process says what the JSON cannot: a shard can end badly while
# every event it sent says pass.
if [ "$list_status" -ne 0 ]; then
  echo "FAIL go list ./... exited with status $list_status, so no other package ran"
  cat "$work/packages.err"
  failed=1
fi
if [ "$other_status" -ne 0 ]; then
  echo "FAIL go test of the other packages exited with status $other_status"
  failed=1
fi
if [ "$build_status" -ne 0 ]; then
  echo "FAIL $app did not compile (go test -c exited with status $build_status)"
  failed=1
fi
if [ "$names_status" -ne 0 ]; then
  echo "FAIL $app: the test binary exited with status $names_status when it listed its tests"
  cat "$work/app.list" "$work/app.list.err"
  failed=1
fi
# A TestMain that returns before m.Run exits 0 and lists nothing, so no shard exists and no
# app line is printed. A package with tests that lists none has failed.
if [ "$build_status" -eq 0 ] && [ "$names_status" -eq 0 ] && [ ! -s "$work/app.names" ]; then
  echo "FAIL $app: the test binary lists no test, so no app test ran"
  cat "$work/app.list" "$work/app.list.err"
  failed=1
fi
if [ "$xargs_status" -ne 0 ]; then
  echo "FAIL $app: xargs exited with status $xargs_status when it started the shards"
  failed=1
fi
for status_file in "$work"/shard-*.status; do
  [ -f "$status_file" ] || continue
  shard_status=$(cat "$status_file")
  if [ "$shard_status" -ne 0 ]; then
    id=${status_file##*/}
    id=${id%.status}
    echo "FAIL $app: $id exited with status $shard_status"
    failed=1
  fi
done
for err_file in "$work"/shard-*.err; do
  [ -s "$err_file" ] || continue
  echo "FAIL $app: ${err_file##*/} holds"
  cat "$err_file"
  failed=1
done

if [ "$failed" -ne 0 ]; then
  # The test binary is the one big file. Only it goes, the JSON and the lists stay to be read.
  rm -f "$work/app.test"
  echo "test.sh: FAILED, the JSON of every run is in $work" >&2
  exit 1
fi
# The folder is this script's own and a passing run has no use for it.
rm -rf "$work"
