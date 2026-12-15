#!/bin/sh
# Tests release/lint-commits.sh against small git repos made in a temp folder, in both
# layouts: walkie inside a repo at walkie/, and walkie as the repo root. It takes a few
# seconds and needs git and jq.
#
# Usage:
#   sh walkie/release/lint-commits.test.sh
set -eu

here=$(cd "$(dirname "$0")" && pwd)
t=$(mktemp -d)
# The temp folder holds git repos, so it goes as a whole when the test ends.
trap 'rm -rf "$t"' EXIT

# The repos must not pick up this machine's git setup, such as signing or hooks.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=Tester GIT_AUTHOR_EMAIL=tester@example.com
export GIT_COMMITTER_NAME=Tester GIT_COMMITTER_EMAIL=tester@example.com
# A run outside GitHub must not see the event of a real workflow run.
unset GITHUB_EVENT_PATH GITHUB_EVENT_NAME GITHUB_SHA

count=0
ok() {
  count=$((count + 1))
  echo "ok $count - $1"
}
not_ok() {
  echo "not ok - $1" >&2
  exit 1
}

# make_repo builds a repo whose walkie folder sits at $2 inside it ("walkie" or ".") and
# holds a few folders, a copy of the linter and one first commit.
make_repo() {
  repo=$1
  w=$repo/$2
  mkdir -p "$w/release" "$w/meow/internal/chatgroups" "$w/integrations/omp" "$w/references"
  cp "$here/lint-commits.sh" "$w/release/lint-commits.sh"
  echo x > "$w/meow/internal/chatgroups/a.go"
  echo x > "$w/integrations/omp/a.ts"
  echo x > "$w/references/a.md"
  mkdir -p "$w/.github"
  echo x > "$w/.github/a.yml"
  git -C "$repo" init -q -b main
  git -C "$repo" add -A
  git -C "$repo" commit -q -m "all: Start"
}

make_repo "$t/private" walkie
lint=$t/private/walkie/release/lint-commits.sh

# msg writes each argument as one line of the message file.
msg() { printf '%s\n' "$@" > "$t/msg"; }

# passes and fails run the linter on the message file, with the commit when one is given.
passes() {
  if out=$(cd "$t/private" && sh "$lint" "$t/msg" ${2:+"$2"} 2>&1); then
    ok "$1"
  else
    not_ok "$1: $out"
  fi
}
fails() {
  if out=$(cd "$t/private" && sh "$lint" "$t/msg" ${3:+"$3"} 2>&1); then
    not_ok "$1 passed"
  fi
  case $out in
    *"$2"*) ok "$1" ;;
    *) not_ok "$1: wanted '$2', got: $out" ;;
  esac
}

long=$(printf 'x%.0s' $(seq 1 80))

# 1. Subjects that follow the rules.
msg "chatgroups: Count creates per day"; passes "a package under meow/internal"
msg "ci+release: Pin the Go version"; passes "two categories joined with +"
msg "all: Rename the fixtures"; passes "the all category"
msg "meta: Add the license"; passes "the meta category"
msg "readme: Shorten the install part"; passes "the readme category"
msg "skill: Name the new command"; passes "the skill category"
msg "integrations/omp: Add the pane hint"; passes "a folder below the top as <folder>/<sub>"
msg "references: Add 2 notes"; passes "a top folder, and a digit is fine after the colon"
msg 'Revert "chatgroups: Count creates per day"'; passes "a revert"
msg "chatgroups: Count creates per day" "" "The old count missed the phone." "" "Task: PLN-x#1"
passes "a body under a blank line"

# 2. Each broken rule.
msg "Count creates per day"; fails "no category" "start with"
msg "chatgroups:Count creates"; fails "no space after the colon" "start with"
msg "groups: Count creates"; fails "a category that is not a folder" "not a folder"
msg "chatgroups/x: Count creates"; fails "a <folder>/<sub> that is not a folder" "not a folder"
msg ".github: Count creates"; fails "a hidden folder as the category" "not a folder"
msg "ci+release+chatgroups: Pin it"; fails "three categories" "more than two"
msg "ci++release: Pin it"; fails "an empty category" "not a folder"
msg "ci+: Pin it"; fails "a trailing +" "not a folder"
msg "chatgroups: count creates"; fails "a small letter after the colon" "capital"
msg "chatgroups: Count creates."; fails "a full stop at the end" "full stop"
msg "chatgroups: Count $long"; fails "a subject over 72 characters" "over 72"
msg "chatgroups: Count creates" "" "Body $long"; fails "a body line over 72 characters" "over 72"
msg ""; fails "an empty message" "empty"

# 3. Lines the length rule leaves alone.
msg "chatgroups: Count creates" "" "https://example.com/$long"
passes "a line that is only a URL"
msg "chatgroups: Count creates" "" "Co-authored-by: Someone With A Long Name <$long@example.com>"
passes "a Co-authored-by line"
msg "chatgroups: Count creates" "# Please enter the commit message $long"
passes "a comment line from git"
msg "chatgroups: Count creates" "# ------------------------ >8 ------------------------" "diff $long"
passes "the diff under the scissors line of git commit -v"

# 4. With no commit, HEAD and the staged files stand in: a package that is only staged counts.
mkdir "$t/private/walkie/meow/internal/fresh"
echo x > "$t/private/walkie/meow/internal/fresh/a.go"
msg "fresh: Add the package"; fails "a package that is not staged yet" "not a folder"
git -C "$t/private" add walkie/meow/internal/fresh
passes "a package that is only staged"
git -C "$t/private" commit -q -m "fresh: Add the package"

# 5. With a commit, its tree and its parent's count: a removal can name what it removes.
git -C "$t/private" rm -q -r walkie/meow/internal/fresh
git -C "$t/private" commit -q -m "fresh: Remove the package"
removal=$(git -C "$t/private" rev-parse HEAD)
echo y > "$t/private/walkie/references/b.md"
git -C "$t/private" add walkie/references/b.md
git -C "$t/private" commit -q -m "references: Add a note"
later=$(git -C "$t/private" rev-parse HEAD)
msg "fresh: Remove the package"; passes "the commit that removes the package" "$removal"
msg "fresh: Touch the package"; fails "a later commit that names the removed package" "not a folder" "$later"

# 6. Walkie as the repo root.
make_repo "$t/public" .
msg "chatgroups: Count creates per day"
if out=$(cd "$t/public" && sh release/lint-commits.sh "$t/msg" 2>&1); then
  ok "the public layout"
else
  not_ok "the public layout: $out"
fi

# 7. CI mode reads the range from the GitHub event.
if out=$(cd "$t/private" && sh "$lint" 2>&1); then
  not_ok "no argument outside GitHub passed"
fi
case $out in
  *usage*) ok "no argument outside GitHub prints usage and fails" ;;
  *) not_ok "no argument outside GitHub: $out" ;;
esac

ci() {
  printf '%s\n' "$2" > "$t/event.json"
  out=$(cd "$t/private" && GITHUB_EVENT_NAME=$1 GITHUB_EVENT_PATH=$t/event.json GITHUB_SHA=${3:-} sh "$lint" 2>&1)
}

base=$(git -C "$t/private" rev-parse HEAD)
git -C "$t/private" checkout -q -b side
echo z > "$t/private/walkie/references/c.md"
git -C "$t/private" add walkie/references/c.md
git -C "$t/private" commit -q -m "references: add a bad note"
bad=$(git -C "$t/private" rev-parse --short HEAD)
git -C "$t/private" checkout -q main
echo z > "$t/private/walkie/references/d.md"
git -C "$t/private" add walkie/references/d.md
git -C "$t/private" commit -q -m "references: Add a good note"
good=$(git -C "$t/private" rev-parse HEAD)
git -C "$t/private" merge -q --no-ff side -m "Merge branch 'side'"
head=$(git -C "$t/private" rev-parse HEAD)

if ci push "{\"before\":\"$base\",\"after\":\"$head\"}"; then
  not_ok "a push with a bad commit passed"
fi
case $out in
  *"$bad"*capital*) ok "a push names its bad commit" ;;
  *) not_ok "a push with a bad commit: $out" ;;
esac
case $out in
  *Merge*) not_ok "a push checked its merge commit: $out" ;;
  *) ok "a push leaves its merge commit out" ;;
esac

zeros=0000000000000000000000000000000000000000
ci push "{\"before\":\"$zeros\",\"after\":\"$good\"}" || not_ok "a first push of a good commit: $out"
ok "a first push checks only its last commit"

if ci pull_request "{\"pull_request\":{\"base\":{\"sha\":\"$base\"},\"head\":{\"sha\":\"$head\"}}}"; then
  not_ok "a pull request with a bad commit passed"
fi
case $out in
  *"$bad"*) ok "a pull request names its bad commit" ;;
  *) not_ok "a pull request with a bad commit: $out" ;;
esac

ci workflow_dispatch "{}" "$good" || not_ok "a manual run on a good commit: $out"
ok "a manual run checks its own commit"

echo "all $count lint-commits checks passed"
