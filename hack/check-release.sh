#!/usr/bin/env bash
# Rehearsals on branches never publish. A tagged run must validate the
# same source and versions before the snapshot and before publication.
set -euo pipefail

if [[ ${1:-} == --publish ]]; then
  : "${APPROVED_COMMIT:?Missing release approval}"
fi
if [[ $GITHUB_REF_TYPE != tag ]]; then
  [[ -z ${APPROVED_COMMIT:-} ]] || { echo 'Select a version tag to approve a release' >&2; exit 1; }
  exit 0
fi

[[ $GITHUB_REF_NAME =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || {
  echo 'Expected a vMAJOR.MINOR.PATCH tag' >&2
  exit 1
}
commit=$(git rev-parse HEAD)
test "$(git rev-parse "$GITHUB_REF^{commit}")" = "$commit"
git merge-base --is-ancestor "$commit" origin/main
if [[ -n ${APPROVED_COMMIT:-} ]]; then
  test "$commit" = "$APPROVED_COMMIT"
fi

version=${GITHUB_REF_NAME#v}
grep -Fx "version: $version" charts/gateway/Chart.yaml
grep -Fx "appVersion: \"$version\"" charts/gateway/Chart.yaml
echo "VERSION=$version" >> "$GITHUB_ENV"
