#!/bin/sh
# Builds one walkie release archive for one OS/architecture target.
#
# A release is built here, on a release machine, and never on a user's machine: the Swift
# helpers are compiled with swiftc while packaging, and the archive carries the binaries.
#
# Usage:
#   release/build.sh                     build this machine's target
#   TARGET=linux/arm64 release/build.sh  build another supported target
#   VERSION=1.2.3 TARGET=darwin/arm64 OUT=/tmp/rel release/build.sh
#
# Environment:
#   VERSION  the release version, required (like 1.2.3)
#   TARGET   os/arch, one of darwin/arm64 linux/arm64 linux/amd64
#   OUT      where the archive, manifest and checksum go (default dist/)
#   SKIP_HELPERS=1  do not compile the macOS helpers (a machine without swiftc)
#   WALKIE_TELEMETRY_ENDPOINT  the collector URL for daily usage counts; empty builds a
#            walkie that counts and sends nothing
#   WALKIE_FEEDBACK_ENDPOINT, WALKIE_FEEDBACK_TOKEN  the feedback collector URL and its
#            token, built in as the fallback when a user has set up no feedback of their own.
#            The token is a secret: pass it only through the environment. Both must be set,
#            else the build has no built-in feedback.
set -eu

repo=$(cd "$(dirname "$0")/.." && pwd)
VERSION=${VERSION:-}
TARGET=${TARGET:-$(uname -s | tr '[:upper:]' '[:lower:]')/$(uname -m)}
OUT=${OUT:-$repo/dist}
SKIP_HELPERS=${SKIP_HELPERS:-}
WALKIE_TELEMETRY_ENDPOINT=${WALKIE_TELEMETRY_ENDPOINT:-}
WALKIE_FEEDBACK_ENDPOINT=${WALKIE_FEEDBACK_ENDPOINT:-}
WALKIE_FEEDBACK_TOKEN=${WALKIE_FEEDBACK_TOKEN:-}

# A collector address outside workers.dev ships a release whose feedback and usage counts go
# nowhere, so the build stops here, before it compiles anything. walkie itself takes only
# https://<labels>.workers.dev with no port, user, path, query or fragment.
check_endpoint() {
  host=${2#https://}
  host=${host%/}
  case $2 in https://*) ;; *) host=. ;; esac
  case $host in
    *[!abcdefghijklmnopqrstuvwxyz0-9.-]*|.*|*..*) ;;
    *?.workers.dev) return 0 ;;
  esac
  echo "$1 must be an https workers.dev collector address with no port, path or query" >&2
  exit 2
}
[ -z "$WALKIE_FEEDBACK_ENDPOINT" ] || check_endpoint WALKIE_FEEDBACK_ENDPOINT "$WALKIE_FEEDBACK_ENDPOINT"
[ -z "$WALKIE_TELEMETRY_ENDPOINT" ] || check_endpoint WALKIE_TELEMETRY_ENDPOINT "$WALKIE_TELEMETRY_ENDPOINT"

# No Intel Mac: its Swift helpers would be built for the wrong processor (BUG-0078).
case $TARGET in
  darwin/arm64|linux/arm64|linux/amd64) ;;
  *) print_usage=1; echo "unsupported target: $TARGET" >&2; exit 2 ;;
esac
if [ -z "$VERSION" ]; then
  echo "set VERSION to the release version, like VERSION=1.2.3" >&2
  exit 2
fi

os=${TARGET%%/*}
arch=${TARGET##*/}
stage=$OUT/stage-$os-$arch
archive=$OUT/walkie_${VERSION}_${os}_${arch}.tar.gz

rm -rf "$stage"
mkdir -p "$stage"

# The application, with the version it will report. The telemetry collector goes in only
# when one is named, so a build without it never sends anything.
ldflags="-s -w -X walkie/internal/buildinfo.Version=$VERSION"
if [ -n "$WALKIE_TELEMETRY_ENDPOINT" ]; then
  ldflags="$ldflags -X walkie/internal/buildinfo.TelemetryEndpoint=$WALKIE_TELEMETRY_ENDPOINT"
fi
# Built-in feedback needs both values: an endpoint with no token, or the reverse, is no use.
if [ -n "$WALKIE_FEEDBACK_ENDPOINT" ] && [ -n "$WALKIE_FEEDBACK_TOKEN" ]; then
  ldflags="$ldflags -X walkie/internal/buildinfo.FeedbackEndpoint=$WALKIE_FEEDBACK_ENDPOINT -X walkie/internal/buildinfo.FeedbackToken=$WALKIE_FEEDBACK_TOKEN"
fi
(cd "$repo/meow" && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
  go build -trimpath -ldflags "$ldflags" -o "$stage/walkie" .)

# The thin integrations: the hooks, the OpenCode plugin, the omp and pi extensions, nothing else.
mkdir -p "$stage/integrations"
cp -R "$repo/integrations/opencode" "$repo/integrations/claude" "$repo/integrations/codex" "$repo/integrations/omp" "$repo/integrations/pi" "$stage/integrations/"

# macOS helpers, compiled here and only here.
helpers='[]'
if [ "$os" = darwin ] && [ -z "$SKIP_HELPERS" ]; then
  mkdir -p "$stage/helpers"
  # The usage text goes inside the binary, because macOS asks the helper itself for Speech.
  swiftc -O "$repo/meow/helpers/walkie-transcribe.swift" -o "$stage/helpers/walkie-transcribe" \
    -Xlinker -sectcreate -Xlinker __TEXT -Xlinker __info_plist -Xlinker "$repo/meow/helpers/walkie-transcribe-Info.plist"
  # A fixed name keeps the Speech answer across updates; the script stops the build if it fails.
  "$repo/meow/helpers/sign-speech-helper.sh" "$stage/helpers/walkie-transcribe"
  # Without the usage text or the self restart, macOS kills the helper on its first voice note.
  if ! grep -q NSSpeechRecognitionUsageDescription "$stage/helpers/walkie-transcribe"; then
    echo "the speech helper has no Speech usage text" >&2
    exit 1
  fi
  if [ "$(env -u WALKIE_TRANSCRIBE_DISCLAIMED "$stage/helpers/walkie-transcribe" --self-check)" != disclaimed ]; then
    echo "the speech helper does not restart itself as its own process" >&2
    exit 1
  fi
  swiftc -O "$repo/meow/helpers/post-return.swift" -o "$stage/helpers/post-return"
  helpers='["walkie-transcribe","post-return"]'
fi

# What this package is: the version, the target, and what it needs from the machine.
cat > "$stage/manifest.json" <<MANIFEST
{
  "name": "walkie",
  "version": "$VERSION",
  "target": "$TARGET",
  "helpers": $helpers,
  "runtime": {
    "go": false,
    "zsh": false,
    "curl": false
  },
  "optional": {
    "ffmpeg": "voice notes need ffmpeg to become text",
    "macos": "darwin/arm64 needs macOS 13 or newer; voice notes need Speech Recognition permission",
    "linux": "linux targets need glibc 2.17 or newer (or a musl host with a static binary)"
  }
}
MANIFEST

cp "$repo/release/README.md" "$stage/README.md"
# The whole skill, so walkie install gives every harness the real instructions.
cp "$repo/SKILL.md" "$stage/SKILL.md"
if [ -d "$repo/references" ]; then
  cp -R "$repo/references" "$stage/references"
fi

# A release holds files and folders only: no links, no state, no credentials.
tar -C "$stage" --no-xattrs --no-acls -czf "$archive" .
sum=$(shasum -a 256 "$archive" | cut -d' ' -f1)
printf '%s  %s\n' "$sum" "$(basename "$archive")" > "$archive.sha256"

echo "$archive"
echo "$sum"
