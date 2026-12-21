#!/usr/bin/env bash
# Check both tags written by GoReleaser, including the Git abbreviation.
set -euo pipefail

repo=ghcr.io/qumine/gateway
: "${VERSION:?Missing release version}"
short=$(git show --format=%h HEAD --quiet)

# Without a draft there is no trusted digest list for a partial build.
if [[ ${1:-} == --check-unused ]]; then
  token=$(curl --retry 3 -fsS -u "$GITHUB_ACTOR:$GH_TOKEN" \
    'https://ghcr.io/token?service=ghcr.io&scope=repository:qumine/gateway:pull' |
    jq -er '.token | select(type == "string" and length > 0)')
  echo "::add-mask::$token"
  response=$(mktemp)
  trap 'rm -f "$response"' EXIT
  for tag in "$VERSION" "$short"; do
    : > "$response"
    status=$(curl --retry 3 -sS -H "Authorization: Bearer $token" \
      -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json' \
      "https://ghcr.io/v2/qumine/gateway/manifests/$tag" -o "$response" -w '%{http_code}')
    if [[ "$status" != 404 ]] || ! jq -es 'length == 1 and [.[0].errors[].code] == ["MANIFEST_UNKNOWN"]' "$response" >/dev/null; then
      echo "Cannot confirm $repo:$tag is unused (HTTP $status). Inspect the registry before retrying." >&2
      exit 1
    fi
  done
  exit 0
fi

# release-draft.py has verified both entries and their common digest.
expected="sha256:$(head -n 1 dist/digests.txt | cut -d' ' -f1)"
[[ "$expected" =~ ^sha256:[0-9a-f]{64}$ ]]
for tag in "$VERSION" "$short"; do
  for delay in 0 2 4; do
    sleep "$delay"
    if index=$(docker buildx imagetools inspect "$repo:$tag" --format '{{json .Manifest}}'); then
      break
    fi
    [[ "$delay" != 4 ]] || exit 1
  done
  jq -e --arg digest "$expected" '
    .digest == $digest and
    ([.manifests[].platform | select(.os=="linux") | .architecture] | sort) == ["amd64","arm64"]
  ' <<< "$index" >/dev/null
done
echo "digest=$expected" >> "$GITHUB_OUTPUT"
