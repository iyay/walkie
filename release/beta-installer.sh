#!/bin/sh
# Packs release archives into one installer file for beta testers.
#
# A tester gets one file and runs one line: sh walkie-beta-install.sh. The file picks the
# archive for their machine, checks it, and starts walkie's own install wizard with it. On a
# machine that has walkie already, the same file updates it instead, so testers keep one line
# for both. WALKIE_LINK_WAIT (seconds, default 60) is how long it waits for the daemon after.
# Running it through sh, not a double-click, keeps macOS Gatekeeper out of the way: the
# archive is unpacked by tar from inside the file, so nothing it unpacks is quarantined.
#
# Usage:
#   OUT=<dir> release/beta-installer.sh dist/walkie_<version>_<os>_<arch>.tar.gz ...
#
# Each archive needs the .sha256 file build.sh writes next to it, and all must be one
# version. The installer goes to $OUT/walkie-beta-install.sh (default: this folder).
set -eu

OUT=${OUT:-$(pwd)}
if [ $# -eq 0 ]; then
  echo "usage: OUT=<dir> release/beta-installer.sh <walkie_<version>_<os>_<arch>.tar.gz>..." >&2
  exit 2
fi

# shasum is on every Mac; most Linux machines have sha256sum instead.
sha() {
  if command -v shasum >/dev/null 2>&1; then shasum -a 256 "$1"; else sha256sum "$1"; fi | cut -d' ' -f1
}

work=$(mktemp -d "${TMPDIR:-/tmp}/walkie-beta-pack.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir "$work/payload"

version=
for archive in "$@"; do
  name=$(basename "$archive")
  case $name in
    walkie_*_*_*.tar.gz) ;;
    *) echo "not a walkie release archive: $archive" >&2; exit 2 ;;
  esac
  # walkie_<version>_<os>_<arch>.tar.gz: the version is what is left before the last two parts.
  rest=${name#walkie_}
  rest=${rest%.tar.gz}
  rest=${rest%_*}
  this=${rest%_*}
  if [ ! -f "$archive.sha256" ]; then
    echo "no checksum file next to $archive" >&2
    exit 2
  fi
  # A wrong archive must never reach a tester, so the sum is checked before packing.
  if [ "$(sha "$archive")" != "$(cut -d' ' -f1 "$archive.sha256")" ]; then
    echo "the checksum does not match: $archive" >&2
    exit 1
  fi
  if [ -n "$version" ] && [ "$version" != "$this" ]; then
    echo "the archives hold two versions: $version and $this" >&2
    exit 2
  fi
  version=$this
  cp "$archive" "$archive.sha256" "$work/payload/"
done

# The part a tester's shell reads. It stops at exit, so the archives after the marker line
# are never read as commands.
cat > "$work/installer" <<'HEADER'
#!/bin/sh
# walkie beta installer. Run it with: sh walkie-beta-install.sh
set -eu
version='@VERSION@'

case $(uname -s) in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) echo "walkie: this computer ($(uname -s)) is not supported; walkie runs on macOS and Linux" >&2; exit 1 ;;
esac
case $(uname -m) in
  arm64|aarch64) arch=arm64 ;;
  x86_64|amd64) arch=amd64 ;;
  *) echo "walkie: this processor ($(uname -m)) is not supported" >&2; exit 1 ;;
esac
# An Intel Mac gets no archive, even one packed in by mistake: its helpers are not built for it.
if [ "$os/$arch" = darwin/amd64 ]; then
  echo "walkie does not run on Intel Macs yet" >&2
  exit 1
fi
name="walkie_${version}_${os}_${arch}.tar.gz"

# Everything is unpacked into a folder of its own and removed when this ends. walkie install
# copies what it needs into its own app folder first.
tmp=$(mktemp -d "${TMPDIR:-/tmp}/walkie-beta.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
line=$(awk '/^__WALKIE_PAYLOAD__$/ { print NR + 1; exit }' "$0")
tail -n +"$line" "$0" | tar -xf - -C "$tmp"

if [ ! -f "$tmp/$name" ]; then
  echo "walkie: this installer has no build for $os/$arch; ask for one that does" >&2
  exit 1
fi
if command -v shasum >/dev/null 2>&1; then
  got=$(shasum -a 256 "$tmp/$name" | cut -d' ' -f1)
else
  got=$(sha256sum "$tmp/$name" | cut -d' ' -f1)
fi
if [ "$got" != "$(cut -d' ' -f1 "$tmp/$name.sha256")" ]; then
  echo "walkie: the $os/$arch archive does not match its checksum; ask for a new copy" >&2
  exit 1
fi

# A machine that has walkie gets an update, not the wizard again: its settings stay.
installed=$HOME/.local/bin/walkie
if [ -x "$installed" ] && [ -f "$HOME/.local/share/walkie/state.json" ]; then
  echo "walkie is installed here: updating it to $version"
  # walkie update refuses while a session is watched, so each one is paused first and
  # resumed after. A paused session keeps its group and number.
  # A shell an agent started is scoped to that agent's workspace, and walkie then refuses to
  # stop a session of another workspace. walkie finds the scope in WALKIE_ROLE and
  # WALKIE_WORKSPACE, and else in the sessions the calling agent owns, which it knows from the
  # agent's own variables. The update serves every session here, so ls, stop and resume run
  # without any of them.
  unscoped() {
    env -u WALKIE_ROLE -u WALKIE_WORKSPACE -u WALKIE_HARNESS -u CODEX_THREAD_ID \
      -u CODEX_SESSION_ID -u PI_SESSION_ID -u CLAUDECODE -u CLAUDE_CODE_SESSION_ID \
      "$installed" "$@"
  }
  watched=$(unscoped ls 2>/dev/null | sed -n 's/^@\([0-9][0-9]*\) .*watching yes.*/\1/p')
  for n in $watched; do
    # A session that is not paused loses its watcher with the daemon and cannot be woken
    # from WhatsApp, so a failed pause is said out loud.
    said=$(unscoped stop "$n" 2>&1) || echo "walkie: session #$n was not paused: $said" >&2
  done
  "$installed" daemon off >/dev/null 2>&1 || true
  failed=0
  "$installed" update --bundle "$tmp/$name" || failed=1
  # The daemon comes back whatever the update did, so the tester is never left offline.
  "$installed" daemon on >/dev/null 2>&1 || true
  wait=${WALKIE_LINK_WAIT:-60}
  i=0
  until "$installed" status 2>/dev/null | grep -q linked; do
    i=$((i + 1))
    [ "$i" -ge "$wait" ] && break
    sleep 1
  done
  i=0
  until "$installed" daemon status 2>/dev/null | grep -q answering; do
    i=$((i + 1))
    [ "$i" -ge "$wait" ] && break
    sleep 1
  done
  for n in $watched; do
    # With no agent of its own, resume lets a paused watcher that still waits take its session
    # back, and has the daemon type the resume into the pane of an agent whose watcher ended.
    # As the caller's agent it would try to move another agent's session here and be refused.
    unscoped resume "$n" || echo "walkie: resume session #$n yourself: walkie resume $n" >&2
  done
  if [ "$failed" -ne 0 ]; then
    echo "walkie: the update failed; walkie stays on the version it had" >&2
    exit 1
  fi
  echo "now: $("$installed" version)"
  exit 0
fi

mkdir "$tmp/app"
tar -xzf "$tmp/$name" -C "$tmp/app"
echo "walkie $version for $os/$arch: starting the install wizard"
"$tmp/app/walkie" install --bundle "$tmp/$name"
exit 0
__WALKIE_PAYLOAD__
HEADER

sed "s/@VERSION@/$version/" "$work/installer" > "$work/walkie-beta-install.sh"
# The archives go after the marker as one plain tar, so the header can unpack them with tar.
tar -C "$work/payload" -cf - . >> "$work/walkie-beta-install.sh"
mkdir -p "$OUT"
mv "$work/walkie-beta-install.sh" "$OUT/walkie-beta-install.sh"
echo "$OUT/walkie-beta-install.sh"
echo "version $version: $(cd "$work/payload" && ls ./*.tar.gz | sed 's|^\./||' | tr '\n' ' ')"
