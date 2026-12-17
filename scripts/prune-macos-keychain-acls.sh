#!/bin/bash
set -euo pipefail

usage() {
  cat <<'HELP'
Usage: scripts/prune-macos-keychain-acls.sh [--apply] [--keychain PATH]

Preview stale trusted applications on ALL generic and internet passwords in
the login keychain, or in one named keychain. No password values are read.
--apply edits access lists in place. macOS may prompt once per item.
Review the preview first. Empty lists require approval on the next read.
HELP
}

apply=0
keychain="$HOME/Library/Keychains/login.keychain-db"
while (($#)); do
  case "$1" in
    --apply) apply=1 ;;
    --keychain)
      [[ $# -ge 2 && -n $2 && $2 != -* ]] || { usage >&2; exit 2; }
      keychain=$2
      shift ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
  esac
  shift
done

[[ $(uname -s) == Darwin ]] || { echo "macOS required" >&2; exit 1; }
[[ -f $keychain ]] || { echo "Keychain file not found" >&2; exit 1; }
dir=$(cd "$(dirname "$0")" && pwd)
tmp=$(/usr/bin/mktemp -d "${TMPDIR:-/tmp}/keychain-acl.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
/usr/bin/xcrun clang -fobjc-arc -Wall -Wextra -Wno-deprecated-declarations \
  -framework Foundation -framework Security "$dir/prune-macos-keychain-acls.m" \
  -o "$tmp/prune-keychain-acls"
"$tmp/prune-keychain-acls" "$keychain" "$apply"
