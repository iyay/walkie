#!/bin/sh
# Signs the speech helper with a fixed name, then checks the signature.
#
# macOS keeps the Speech Recognition answer together with the helper's signing rule. The
# linker's own signature names the exact build, so every new build lost the answer. A rule
# that names only the identifier holds for every build, so the answer stays across updates.
#
# Usage: sign-speech-helper.sh [--check] <helper>
#   --check  skip the signing and only check, so a test can see a wrong signature refused
set -eu

identifier=dev.walkie.transcribe
requirement="designated => identifier \"$identifier\""

check=
if [ "${1:-}" = --check ]; then
  check=1
  shift
fi
if [ $# -ne 1 ]; then
  echo "usage: sign-speech-helper.sh [--check] <helper>" >&2
  exit 1
fi
helper=$1
if [ ! -f "$helper" ]; then
  echo "the speech helper is missing: $helper" >&2
  exit 1
fi

if [ -z "$check" ]; then
  if ! codesign -f -s - -i "$identifier" -r="$requirement" "$helper"; then
    echo "codesign could not sign the speech helper: $helper" >&2
    exit 1
  fi
fi

# codesign writes the identifier on stderr and the requirement on stdout.
if ! info=$(codesign -dv "$helper" 2>&1 >/dev/null); then
  echo "the speech helper has no signature: $helper" >&2
  exit 1
fi
if ! printf '%s\n' "$info" | grep -qxF "Identifier=$identifier"; then
  echo "the speech helper is not signed as $identifier" >&2
  exit 1
fi
if ! got=$(codesign -d -r- "$helper"); then
  echo "codesign could not read the speech helper's signing rule: $helper" >&2
  exit 1
fi
if [ "$got" != "$requirement" ]; then
  echo "the speech helper's signing rule is not: $requirement" >&2
  exit 1
fi
