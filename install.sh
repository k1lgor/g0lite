#!/bin/sh
# Install g0lite and its short alias g0 from GitHub releases.
set -eu

REPO="${G0LITE_REPO:-k1lgor/g0lite}"
VERSION="${G0LITE_VERSION:-}"
INSTALL_DIR="${G0LITE_INSTALL_DIR:-${HOME:-}/.local/bin}"
DOWNLOAD_BASE="${G0LITE_DOWNLOAD_BASE:-}"

fail() {
  printf 'install.sh: %s\n' "$*" >&2
  exit 1
}

have() {
  command -v "$1" >/dev/null 2>&1
}

uname_s=$(uname -s 2>/dev/null || true)
case "$uname_s" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  MINGW*|MSYS*|CYGWIN*) fail "On Windows run install.ps1 in PowerShell instead." ;;
  *) fail "Unsupported operating system: $uname_s" ;;
esac

uname_m=$(uname -m 2>/dev/null || true)
case "$uname_m" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) fail "Unsupported CPU architecture: $uname_m" ;;
esac

case "$os/$arch" in
  linux/amd64|linux/arm64|darwin/amd64|darwin/arm64) ;;
  *) fail "No prebuilt binary for $os/$arch" ;;
esac

ASSET="g0lite-${os}-${arch}"
if [ -z "$DOWNLOAD_BASE" ]; then
  if [ -n "$VERSION" ]; then
    DOWNLOAD_BASE="https://github.com/${REPO}/releases/download/${VERSION}"
  else
    DOWNLOAD_BASE="https://github.com/${REPO}/releases/latest/download"
  fi
fi

tmpdir=$(mktemp -d 2>/dev/null || mktemp -d -t g0lite-install)
cleanup() {
  rm -rf "$tmpdir"
}
trap cleanup EXIT INT TERM HUP

download() {
  url=$1
  dest=$2
  if have curl; then
    curl -fsSL "$url" -o "$dest"
  elif have wget; then
    wget -qO "$dest" "$url"
  else
    fail "curl or wget is required to download $url"
  fi
}

printf 'Downloading %s...\n' "$ASSET"
download "$DOWNLOAD_BASE/$ASSET" "$tmpdir/$ASSET"
download "$DOWNLOAD_BASE/SHA256SUMS" "$tmpdir/SHA256SUMS"

expected=$(awk -v f="$ASSET" '$2 == f { print $1; exit }' "$tmpdir/SHA256SUMS")
[ -n "$expected" ] || fail "No checksum for $ASSET in SHA256SUMS"

if have sha256sum; then
  actual=$(sha256sum "$tmpdir/$ASSET" | awk '{ print $1 }')
elif have shasum; then
  actual=$(shasum -a 256 "$tmpdir/$ASSET" | awk '{ print $1 }')
else
  fail "sha256sum or shasum is required to verify the download"
fi

expected=$(printf '%s' "$expected" | tr 'A-F' 'a-f')
actual=$(printf '%s' "$actual" | tr 'A-F' 'a-f')
[ "$actual" = "$expected" ] || fail "Checksum mismatch for $ASSET (expected $expected, got $actual)"

mkdir -p "$INSTALL_DIR"
if have install; then
  install -m 755 "$tmpdir/$ASSET" "$INSTALL_DIR/g0lite"
else
  cp "$tmpdir/$ASSET" "$INSTALL_DIR/g0lite"
  chmod 755 "$INSTALL_DIR/g0lite"
fi
cp "$INSTALL_DIR/g0lite" "$INSTALL_DIR/g0"
printf 'Installed g0lite and g0 to %s\n' "$INSTALL_DIR"

case ":${PATH:-}:" in
  *":$INSTALL_DIR:"*) ;;
  *)
    printf 'Add %s to your PATH, then run: g0lite\n' "$INSTALL_DIR"
    printf '  export PATH="%s:$PATH"\n' "$INSTALL_DIR"
    ;;
esac
