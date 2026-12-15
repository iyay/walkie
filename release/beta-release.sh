#!/bin/sh
# Builds a walkie beta and, when asked, updates this machine and uploads it for testers.
#
# Usage:
#   release/beta-release.sh             build the beta targets and pack one installer
#   release/beta-release.sh --local     also update walkie on this machine with it
#   release/beta-release.sh --upload    also put it on Google Drive with rclone, and export
#                                       the source to the public repo
#
# Both flags can go together: this machine is updated first, and a failed update stops the
# upload, so testers never get a build that did not install here.
#
# The export runs only in the private repo, which has publish/export.sh, and only after the
# first export was run by hand (a published/* tag exists). The beta must then be built from
# origin/main. A dry run of the export comes before the build, so no beta ships with a source
# that cannot go public. The real export comes after the upload; when it fails, the beta
# stays uploaded and the command to run again is printed.
#
# Environment:
#   WALKIE_BETA_BASE     the version the beta leads to (default 0.1.52)
#   WALKIE_BETA_TARGETS  the targets to build (default: darwin/arm64 linux/arm64 linux/amd64)
#   WALKIE_BETA_REMOTE   the rclone path of the installer (default
#                        gdrive:walkie-beta/walkie-beta-install.sh); the same path every time,
#                        so the shared link stays the same
#   WALKIE_BETA_DIR      where each beta's folder goes (default ~/Desktop/walkie-beta)
#   WALKIE_STATE         this machine's walkie state; its feedback setup is built in
#   WALKIE_PUBLISH       0 leaves the public export out of --upload
#
# The feedback token is read from the state folder by this script and handed to build.sh
# through the environment only. It never shows on screen.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
local_update=
upload=
for arg in "$@"; do
  case $arg in
    --local) local_update=1 ;;
    --upload) upload=1 ;;
    *) echo "usage: release/beta-release.sh [--local] [--upload]" >&2; exit 2 ;;
  esac
done

BASE=${WALKIE_BETA_BASE:-0.1.52}
TARGETS=${WALKIE_BETA_TARGETS:-darwin/arm64 linux/arm64 linux/amd64}
REMOTE=${WALKIE_BETA_REMOTE:-gdrive:walkie-beta/walkie-beta-install.sh}
BETA_DIR=${WALKIE_BETA_DIR:-$HOME/Desktop/walkie-beta}
STATE=${WALKIE_STATE:-$HOME/.local/state/walkie}

# Everything is checked before the first build, so a refusal costs nothing.
# A beta names the commit it came from, so that commit must hold every change in it.
if [ -n "$(git -C "$here" status --porcelain --untracked-files=no)" ]; then
  echo "the repository has uncommitted changes; commit them so the beta matches its commit" >&2
  exit 1
fi
if [ -n "$upload" ] && ! command -v rclone >/dev/null 2>&1; then
  echo "rclone is missing: brew install rclone, then rclone config with a Google Drive remote named gdrive" >&2
  exit 1
fi
root=$(git -C "$here" rev-parse --show-toplevel)
export_sh=$root/publish/export.sh
publish=
if [ -n "$upload" ] && [ -f "$export_sh" ] && [ "${WALKIE_PUBLISH:-1}" != 0 ]; then
  git -C "$root" fetch -q --tags origin
  if [ -z "$(git -C "$root" tag -l 'published/*')" ]; then
    echo "the first export has not run, so this beta is not exported; run publish/export.sh by hand first" >&2
  else
    publish=1
    # The export and both its runs use this sha, so a landing during the build changes nothing.
    sha=$(git -C "$root" rev-parse HEAD)
    if [ "$sha" != "$(git -C "$root" rev-parse origin/main)" ]; then
      echo "this commit is not origin/main, and only main goes public; build the beta from origin/main" >&2
      exit 1
    fi
  fi
fi

# The g marks the commit, the way git describe does, and keeps the part from being all digits.
version="$BASE-beta.$(date -u +%Y%m%d%H%M).g$(git -C "$here" rev-parse --short=8 HEAD)"
out=$BETA_DIR/$version
mkdir -p "$out"

endpoint=
token=
config=$STATE/feedback/config.json
if [ -f "$config" ]; then
  endpoint=$(grep -o '"endpoint":"[^"]*"' "$config" | cut -d'"' -f4 || true)
  token=$(grep -o '"token":"[^"]*"' "$config" | cut -d'"' -f4 || true)
fi
if [ -z "$endpoint" ] || [ -z "$token" ]; then
  echo "no feedback setup in $STATE: this beta has no built-in feedback and sends no usage counts" >&2
  endpoint=
  token=
fi

echo "walkie $version"
if [ -n "$publish" ]; then
  echo "  checking the public export"
  if ! sh "$export_sh" "$version" --commit "$sha" --dry-run; then
    echo "the export dry run failed, so no beta was built" >&2
    exit 1
  fi
fi
for target in $TARGETS; do
  echo "  building $target"
  VERSION=$version TARGET=$target OUT=$out \
    WALKIE_TELEMETRY_ENDPOINT=$endpoint WALKIE_FEEDBACK_ENDPOINT=$endpoint WALKIE_FEEDBACK_TOKEN=$token \
    "$here/build.sh" >/dev/null
done
OUT=$out "$here/beta-installer.sh" "$out"/walkie_"$version"_*.tar.gz >/dev/null
installer=$out/walkie-beta-install.sh
echo "installer: $installer"

if [ -n "$local_update" ]; then
  echo "updating this machine"
  sh "$installer"
fi

if [ -n "$upload" ]; then
  echo "uploading to $REMOTE"
  rclone copyto "$installer" "$REMOTE"
  link=$(rclone link "$REMOTE")
  # Drive links name the file as ?id=<id> or /d/<id>/; the direct download needs the id.
  id=$(printf '%s\n' "$link" | sed -n -e 's/.*[?&]id=\([^&]*\).*/\1/p' -e 's|.*/d/\([^/?]*\).*|\1|p' | head -n 1)
  if [ -z "$id" ]; then
    echo "uploaded, but the link has no file id: $link" >&2
    exit 1
  fi
  # The older drive.google.com/uc link answers a script with a virus scan warning page, so
  # the line uses the direct download with that warning confirmed.
  echo "testers install or update with:"
  echo "curl -fL -o walkie-beta-install.sh \"https://drive.usercontent.google.com/download?id=$id&export=download&confirm=t\" && sh walkie-beta-install.sh"
fi

if [ -n "$publish" ]; then
  echo "exporting to the public repo"
  if ! sh "$export_sh" "$version" --commit "$sha"; then
    echo "the beta is uploaded, but the public export failed; run it again before the next release:" >&2
    echo "sh $export_sh $version --commit $sha" >&2
    exit 1
  fi
fi
