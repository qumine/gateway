#!/usr/bin/env bash
# A push can fail after writing the manifest. Never overwrite a conflicting tag.
set -euo pipefail
script=$PWD/hack/release-chart.sh
images=$PWD/hack/verify-release-images.sh
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
cd "$dir"
export VERSION=1.2.3 GH_TOKEN=fixture GITHUB_ACTOR=test GITHUB_OUTPUT=$dir/output
export file=qumine-gateway-$VERSION.tgz
mkdir bin dist
echo chart > "dist/$file"
printf '{"layers":[{"digest":"sha256:%s"}]}' "$(sha256sum "dist/$file" | cut -d' ' -f1)" > manifest
export digest="sha256:$(sha256sum manifest | cut -d' ' -f1)"

cat > bin/curl <<'EOF'
#!/usr/bin/env bash
if [[ "$*" == *ghcr.io/token* ]]; then echo '{"token":"fixture"}'; exit; fi
while [[ $1 != -o ]]; do
  if [[ $1 == */qumine/gateway/manifests/* ]]; then
    tag=${1##*/}
    echo "$tag" >> probes
  fi
  shift
done
if [[ $tag == "abcdef0" && -n $conflict ]]; then
  echo '{"errors":[{"code":"DENIED"}]}' > "$2"
  echo "$conflict"
elif [[ -f pushed ]]; then
  cp manifest "$2"
  echo 200
else
  echo '{"errors":[{"code":"MANIFEST_UNKNOWN"}]}' > "$2"
  echo 404
fi
EOF
cat > bin/helm <<'EOF'
#!/usr/bin/env bash
case "$1" in
  registry) cat >/dev/null ;;
  show) echo "version: $VERSION" ;;
  push) echo push >> pushed; exit 1 ;;
  pull)
    if [[ ! -f pulled ]]; then touch pulled; exit 1; fi
    cp "dist/$file" "$6/"
    echo "Digest: $digest" ;;
  *) exit 1 ;;
esac
EOF
printf '#!/bin/sh\nexit 0\n' > bin/sleep
printf '#!/bin/sh\necho abcdef0\n' > bin/git
cat > bin/docker <<'EOF'
#!/usr/bin/env bash
if [[ ! -f inspected ]]; then touch inspected; exit 1; fi
echo '{"digest":"'"$digest"'","manifests":[{"platform":{"os":"linux","architecture":"amd64"}},{"platform":{"os":"linux","architecture":"arm64"}}]}'
EOF
chmod +x bin/{helm,curl,sleep,git,docker}
export PATH="$dir/bin:$PATH"
bash "$images" --check-unused
printf '%s\n' 1.2.3 abcdef0 | diff - probes
for status in 200 403 404; do
  if conflict=$status bash "$images" --check-unused; then
    echo "Accepted existing or indeterminate native image (HTTP $status)" >&2
    exit 1
  fi
done

printf '%s  ghcr.io/qumine/gateway:1.2.3\n' "${digest#sha256:}" > dist/digests.txt
bash "$images"
if digest="sha256:$(printf '%064d' 0)" bash "$images"; then
  echo "Accepted moved image tag" >&2
  exit 1
fi
: > output
bash "$script"
grep -Fx "digest=$digest" output
test "$(CHART_DIGEST=$digest bash "$script" stable)" = "$VERSION"
if digest="sha256:$(printf '%064d' 0)" bash "$script"; then
  echo "Accepted conflicting pull digest" >&2
  exit 1
fi
echo '{"layers":[{"digest":"different"}]}' > manifest
if bash "$script"; then
  echo "Accepted conflicting chart archive" >&2
  exit 1
fi
test "$(cat pushed)" = push
