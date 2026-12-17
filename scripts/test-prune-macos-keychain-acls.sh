#!/bin/bash
# No login keychain access. --interactive also tests the real write and re-read.
set -euo pipefail
cd "$(dirname "$0")"
tool=./prune-macos-keychain-acls.sh
tmp=$(/usr/bin/mktemp -d "${TMPDIR:-/tmp}/test-keychain-acl.XXXXXXXX")
kc="$tmp/disposable.keychain"
cleanup() {
  if [[ -f $kc ]]; then /usr/bin/security delete-keychain "$kc"; fi
  rm -rf "$tmp"
}
trap cleanup EXIT
/usr/bin/xcrun clang -fobjc-arc -Wall -Wextra -Wno-deprecated-declarations \
  -framework Foundation -framework Security test-prune-macos-keychain-acls.m -o "$tmp/test"
cp /usr/bin/true "$tmp/removed"
"$tmp/test" "$tmp/removed"

# A disappearing executable and a valid reader on a single item.
/usr/bin/security create-keychain -p synthetic "$kc"
/usr/bin/security unlock-keychain -p synthetic "$kc"
cp /usr/bin/true "$tmp/removed"
/usr/bin/security add-generic-password -a dummy -s acl-test -w synthetic \
  -T "$tmp/removed" -T /usr/bin/security "$kc"
rm "$tmp/removed"
if "$tool" --keychain "$kc" --aply >/dev/null 2>&1; then exit 1; fi
before=$(/usr/bin/security dump-keychain -a "$kc")
preview=$("$tool" --keychain "$kc")
echo "$preview"
[[ $preview == *'Dry run  stale references: 1  affected items: 1'* ]]
[[ $preview != *synthetic* && $preview != *dummy* ]]
[[ $before == "$(/usr/bin/security dump-keychain -a "$kc")" ]]
if [[ ${1:-} == --interactive ]]; then
  echo 'Approve only acl-test in disposable.keychain with the test password synthetic.'
  "$tool" --keychain "$kc" --apply
  [[ $("$tool" --keychain "$kc") == *'Dry run  stale references: 0 '* ]]
  [[ $(/usr/bin/security find-generic-password -s acl-test -a dummy -w "$kc") == synthetic ]]
fi
echo PASS
