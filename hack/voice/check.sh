#!/bin/sh
# Optional cross-repository proof. Neither project's normal build needs the other.
set -eu
cd "$(dirname "$0")"
gateway=$(cd ../.. && pwd)
server=$(cd "${SERVER_DIR:-$gateway/../server}" && pwd)
work=$(mktemp -d)
trap 'rm -f "$work/go.work" "$work/go.work.sum"; rmdir "$work"' EXIT
export GOWORK="$work/go.work"
go work init "$PWD" "$gateway" "$server"
go test -race -count=3 .
if [ "${VOICE_LOAD:-0}" = 1 ]; then
    go test -race -tags load -run TestSwitchUnderLoad -count=1 -v .
fi
