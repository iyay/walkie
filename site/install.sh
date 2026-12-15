#!/bin/sh
# Installs the newest stable walkie. Run it with:
#   curl -fsSL https://iyay.github.io/walkie/install.sh | sh
# All the work sits in one function, and the last line calls it. If the download stops
# half way, the call is missing and nothing runs.

main() {
  set -eu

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
  # There is no build for an Intel Mac: its helpers are not built for it.
  if [ "$os/$arch" = darwin/amd64 ]; then
    echo "walkie does not run on Intel Macs yet" >&2
    exit 1
  fi

  # A machine that has walkie keeps its settings. This script only does a first install.
  if [ -x "$HOME/.local/bin/walkie" ] && [ -f "$HOME/.local/share/walkie/state.json" ]; then
    echo "walkie is already installed here. To get the newest version, run: walkie update"
    exit 0
  fi

  # The install wizard asks questions. Under curl | sh the shell reads this script from its
  # input, so the answers must come from the terminal itself.
  tty=${WALKIE_INSTALL_TTY:-/dev/tty}
  if ! ( : < "$tty" ) 2>/dev/null; then
    echo "walkie: the install wizard needs a terminal to ask its questions; run the install line in a terminal" >&2
    exit 1
  fi

  # The newest stable version is where the "latest" address sends the browser, ending in
  # /tag/v<version>. No token is needed. Only x.y.z is accepted, so nothing odd from the
  # reply ends up in a URL or a path below.
  repo=https://github.com/iyay/walkie/releases
  url=$(curl -fsSL --proto '=https' --proto-redir '=https' -o /dev/null -w '%{url_effective}' "$repo/latest") || {
    echo "walkie: could not find the newest release; check the network and try again" >&2
    exit 1
  }
  version=${url##*/tag/v}
  case $version in
    ''|*[!0-9.]*|.*|*.|*..*|*.*.*.*) version= ;;
    *.*.*) ;;
    *) version= ;;
  esac
  if [ -z "$version" ]; then
    echo "walkie: the newest release has a name that is not a version like 1.2.3; nothing was installed" >&2
    exit 1
  fi
  archive="walkie_${version}_${os}_${arch}.tar.gz"

  # Everything lands in a folder of its own that goes away when this ends. walkie install
  # copies what it needs into its own app folder first.
  tmp=$(mktemp -d "${TMPDIR:-/tmp}/walkie-install.XXXXXX")
  trap 'rm -r "$tmp"' EXIT
  for file in "$archive" "$archive.sha256"; do
    curl -fsSL --proto '=https' --proto-redir '=https' -o "$tmp/$file" "$repo/download/v$version/$file" || {
      echo "walkie: could not download $file; nothing was installed" >&2
      exit 1
    }
  done

  if command -v shasum >/dev/null 2>&1; then
    got=$(shasum -a 256 "$tmp/$archive" | cut -d' ' -f1)
  elif command -v sha256sum >/dev/null 2>&1; then
    got=$(sha256sum "$tmp/$archive" | cut -d' ' -f1)
  else
    echo "walkie: found neither shasum nor sha256sum to check the download with; nothing was installed" >&2
    exit 1
  fi
  if [ "$got" != "$(cut -d' ' -f1 "$tmp/$archive.sha256")" ]; then
    echo "walkie: the download does not match its checksum; nothing was installed" >&2
    exit 1
  fi

  mkdir "$tmp/app"
  tar -xzf "$tmp/$archive" -C "$tmp/app"
  echo "walkie $version for $os/$arch: starting the install wizard"
  "$tmp/app/walkie" install --bundle "$tmp/$archive" < "$tty"
}

main "$@"
