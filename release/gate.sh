#!/bin/sh
# Runs every check of walkie, cheapest first, and stops at the first one that fails.
#
# This is the one list of gates. An agent runs it before a land, and the GitHub workflow
# calls it too, so the two can never drift apart.
#
# Usage:
#   walkie/release/gate.sh       from any folder; it takes no flags
#
# walkie lives in two places: as the folder walkie/ of the private repo, and as the root of
# the public repo. The gate finds its folders from its own path, so it runs the same in both.
#
# It exits 0 only when all eight gates passed. A missing program fails the run. Only one part
# of a gate depends on the place: the publish tests sit next to walkie in the private repo,
# so gate 8 runs them there, and says it left them out in the public repo, which has none.
set -eu

# The two tools are pinned here, so every machine runs the same checks.
staticcheck_version=v0.8.2
govulncheck_version=v1.10.0

walkie=$(cd "$(dirname "$0")/.." && pwd -P)
meow=$walkie/meow

# The tools go into their own folder, named after the versions. It is left in place, so a
# second run skips the build. They never go into the caller's own GOBIN or into go.mod.
#
# The folder sits under the caller's home, because the gate runs whatever it finds in it. A
# temp folder can be one every user of the machine may write, so another user could put a
# program there. With no home folder the run stops here.
tools=${HOME:?is not set, so the gate has no folder for its tools}/.cache/walkie-gate-tools-$staticcheck_version-$govulncheck_version

gate() { echo "gate: $1"; }

failed() {
  echo "gate: FAILED: $1" >&2
  exit 1
}

for program in gofmt go bun git jq uname; do
  command -v "$program" >/dev/null 2>&1 || failed "$program is missing"
done

root=$(git -C "$walkie" rev-parse --show-toplevel) || failed "$walkie is not in a git repo"

cd "$meow"

gate "1/8 gofmt"
unformatted=$(gofmt -l .) || failed "gofmt"
if [ -n "$unformatted" ]; then
  echo "$unformatted" >&2
  failed "gofmt wants to change the files above"
fi

# Some files are built on one system only. Each check below runs once per release target,
# so a Mac also catches what would break the Linux build.
for os in darwin linux; do
  gate "2/8 go vet, GOOS=$os"
  GOOS=$os go vet ./... || failed "go vet, GOOS=$os"
done

gate "3/8 staticcheck $staticcheck_version"
if [ ! -x "$tools/staticcheck" ]; then
  GOBIN=$tools go install "honnef.co/go/tools/cmd/staticcheck@$staticcheck_version" || failed "install staticcheck"
fi
for os in darwin linux; do
  GOOS=$os "$tools/staticcheck" ./... || failed "staticcheck, GOOS=$os"
done

gate "4/8 govulncheck $govulncheck_version"
if [ ! -x "$tools/govulncheck" ]; then
  GOBIN=$tools go install "golang.org/x/vuln/cmd/govulncheck@$govulncheck_version" || failed "install govulncheck"
fi
"$tools/govulncheck" ./... || failed "govulncheck"

# The Go tests run through test.sh, which gives them a clean environment itself and splits
# the slow package over a few processes. Linux keeps the race detector. The Mac leaves it
# out: with it a run is too slow for the macOS job, and a race in code both systems build
# still shows on Linux. So the gate takes no flag and picks it from the system.
gate "5/8 go tests"
case $(uname -s) in
  Linux) race=--race ;;
  *) race= ;;
esac
# $race is empty or one word, so it stays unquoted.
# shellcheck disable=SC2086
sh "$walkie/release/test.sh" $race || failed "go tests"

cd "$walkie"

gate "6/8 bun test"
bun test integrations || failed "bun test"

gate "7/8 collector tests"
# The collector is the maintainer's own server, so the public export leaves it out.
if [ -d collector ]; then
  bun test ./collector/ || failed "bun test collector"
else
  echo "gate: no collector folder, so the collector tests are left out"
fi

gate "8/8 commit lint"
sh release/lint-commits.test.sh || failed "lint-commits.test.sh"
if [ "$root" != "$walkie" ] && [ -d "$root/publish" ]; then
  sh "$root/publish/export.test.sh" || failed "export.test.sh"
  sh "$root/publish/hooks/commit-msg.test.sh" || failed "commit-msg.test.sh"
  sh "$root/publish/private-check.test.sh" || failed "private-check.test.sh"
  sh "$root/publish/public-text.test.sh" || failed "public-text.test.sh"
  sh "$root/publish/stable-release.test.sh" || failed "stable-release.test.sh"
else
  echo "gate: no publish folder next to walkie, so the publish tests are left out"
fi

echo "gate: all eight gates passed"
