#!/bin/sh
# Checks commit messages against walkie's subject rules. The rules come from the Ladybird
# browser's lint-commits.yml, so a subject reads like "release: Add a beta flag".
#
# Usage:
#   sh release/lint-commits.sh <message file> [<commit>]
#       Checks one message. A category must be a folder in that commit or in its parent,
#       so a commit that removes a package can still name it. With no commit, HEAD and the
#       staged files stand in; the commit-msg hook uses it that way.
#   sh release/lint-commits.sh
#       In GitHub Actions only: checks every commit the push or pull request brings, except
#       merges, each against its own tree.
#
# It prints one line for each broken rule and exits 1, or prints nothing and exits 0. A
# wrong call exits 2. It knows nothing private: the private repo adds its own checks.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
walkie=$(cd "$here/.." && pwd)
# The walkie folder is the repo root in the public repo and walkie/ in the private one.
# Git runs a hook from a linked worktree with GIT_DIR set and no GIT_WORK_TREE. Then git takes
# the folder it starts in as the top, so -C walkie would give an empty prefix. Dropping both
# lets git find the real top itself. GIT_INDEX_FILE stays, since is_folder reads staged names.
prefix=$(unset GIT_DIR GIT_WORK_TREE; git -C "$walkie" rev-parse --show-prefix)

usage() {
  echo "usage: sh release/lint-commits.sh <message file> [<commit>]" >&2
  echo "       sh release/lint-commits.sh    (inside GitHub Actions only)" >&2
  exit 2
}

failures=0
fail() {
  echo "$1: $2"
  failures=$((failures + 1))
}

# is_folder says whether the walkie folder holds the folder $2 in commit $1 or its parent.
# With no commit it looks at HEAD and at the staged files.
is_folder() {
  if [ -n "$1" ]; then
    for rev in "$1" "$1^"; do
      if [ "$(git -C "$walkie" cat-file -t "$rev:$prefix$2" 2>/dev/null)" = tree ]; then
        return 0
      fi
    done
    return 1
  fi
  if [ "$(git -C "$walkie" cat-file -t "HEAD:$prefix$2" 2>/dev/null)" = tree ]; then
    return 0
  fi
  [ -n "$(git -C "$walkie" ls-files -- ":(top)$prefix$2/" | head -n 1)" ]
}

# good_category says whether $1 may stand before the colon, for commit $2.
good_category() {
  case $1 in
    all | ci | meta | readme | skill) return 0 ;;
    # No empty name, no hidden folder like .github (that one is ci), and at most one slash.
    '' | .* | */.* | */*/*) return 1 ;;
  esac
  if is_folder "$2" "$1"; then
    return 0
  fi
  case $1 in
    */*) return 1 ;;
  esac
  is_folder "$2" "meow/internal/$1"
}

# lint_message checks the message in file $1. $2 is the commit or empty, $3 names the
# message in what it prints.
lint_message() {
  # Git puts its comment lines in the file, and with commit -v a diff under a scissors line.
  text=$(sed -e '/^# -* >8 -*$/,$d' -e '/^#/d' "$1")
  subject=$(printf '%s\n' "$text" | sed -n '1p')
  if [ -z "$subject" ]; then
    fail "$3" "the subject is empty"
    return
  fi
  case $subject in
    'Revert "'*) ;;
    *': '*)
      categories=${subject%%: *}
      case $categories in
        *' '*) fail "$3" "the subject must start with <category>: : $subject" ;;
        *)
          n=0
          bad=
          # A trailing + gives no field when split, so it is named as an empty category.
          case $categories in
            +* | *+ | *++*) bad=" (empty)" ;;
          esac
          old_ifs=$IFS
          IFS=+
          set -f
          for c in $categories; do
            n=$((n + 1))
            good_category "$c" "$2" || bad="$bad $c"
          done
          set +f
          IFS=$old_ifs
          if [ "$n" -gt 2 ]; then
            fail "$3" "more than two categories; use all: : $subject"
          fi
          if [ -n "$bad" ]; then
            fail "$3" "not a folder or a known category:$bad: $subject"
          fi
          ;;
      esac
      case ${subject#*: } in
        [ABCDEFGHIJKLMNOPQRSTUVWXYZ[:digit:]]*) ;;
        *) fail "$3" "a capital letter or a digit must follow the colon: $subject" ;;
      esac
      ;;
    *) fail "$3" "the subject must start with <category>: : $subject" ;;
  esac
  case $subject in
    *.) fail "$3" "the subject ends with a full stop: $subject" ;;
  esac
  # A line that is only a URL cannot be cut, and a Co-authored-by line is GitHub's own form.
  long=$(printf '%s\n' "$text" | awk '
    length($0) > 72 && $0 !~ /^[ \t]*https?:\/\/[^ \t]+[ \t]*$/ && $0 !~ /^Co-authored-by: / { print NR }')
  for line in $long; do
    fail "$3" "line $line is over 72 characters"
  done
}

if [ $# -ge 1 ]; then
  [ $# -le 2 ] || usage
  if [ ! -f "$1" ]; then
    echo "lint-commits: no message file $1" >&2
    exit 2
  fi
  commit=${2:-}
  name=message
  if [ -n "$commit" ]; then
    if ! git -C "$walkie" rev-parse -q --verify "$commit^{commit}" >/dev/null; then
      echo "lint-commits: no commit $commit" >&2
      exit 2
    fi
    name=$(git -C "$walkie" rev-parse --short "$commit")
  fi
  lint_message "$1" "$commit" "$name"
else
  [ -n "${GITHUB_EVENT_PATH:-}" ] || usage
  command -v jq >/dev/null 2>&1 || {
    echo "lint-commits: jq is missing" >&2
    exit 2
  }
  event=$GITHUB_EVENT_PATH
  case ${GITHUB_EVENT_NAME:-} in
    pull_request)
      range="$(jq -r '.pull_request.base.sha // empty' "$event")..$(jq -r '.pull_request.head.sha // empty' "$event")"
      ;;
    push)
      before=$(jq -r '.before // empty' "$event")
      after=$(jq -r '.after // empty' "$event")
      [ -n "$after" ] || usage
      # The first push of a branch has no commit before it: GitHub sends all zeros.
      case $before in
        *[!0]*) range="$before..$after" ;;
        *) range="$after^!" ;;
      esac
      ;;
    *) range="${GITHUB_SHA:-HEAD}^!" ;;
  esac
  if ! commits=$(git -C "$walkie" rev-list --no-merges --reverse "$range"); then
    echo "lint-commits: cannot read the commits $range" >&2
    exit 2
  fi
  message=$(mktemp)
  trap 'rm -f "$message"' EXIT
  for c in $commits; do
    git -C "$walkie" log -1 --format=%B "$c" > "$message"
    lint_message "$message" "$c" "$(git -C "$walkie" rev-parse --short "$c")"
  done
fi

[ "$failures" -eq 0 ]
