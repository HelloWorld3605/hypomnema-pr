#!/bin/sh
# Builds the control plane for Linux into dist/, each with a manifest in the node's format (version, url, sha256),
# which `hypomnema update` reads (issue #279, as Beszel's hub reads its release assets). The web client must be
# built first (web/dist is embedded). Run by `make release-controlplane` after `make release-node`, which empties
# dist/; the release workflow publishes dist/ to a GitHub release. The control plane carries Codex's bundled model
# catalog (internal/controlplane/modelgateway/codexmodels, issue #907), so its Apache 2.0 license and notice go out
# beside it, as third_party-codex-LICENSE and third_party-codex-NOTICE (Apache License 2.0, section 4 (a) and (d)).
# It also carries OpenCode's CLI prompt and tool schemas as OmniRoute copied them (modelgateway/opencodefree, issue
# #1706), so OmniRoute's MIT license and notice go out beside it too, as third_party-omniroute-LICENSE and
# third_party-omniroute-NOTICE.
#
#   release-controlplane.sh <version> <owner/repository> <go build ldflags>
#
# DIST names another folder than dist/. RELEASE_DRY_RUN=1 builds nothing and needs neither build: it writes only the
# files that go beside the binaries, which a test checks (internal/controlplane/modelgateway/release_test.go).
set -eu

version=$1
repo=$2
ldflags=$3
dist=${DIST:-dist}
dry=${RELEASE_DRY_RUN:-}

if [ -z "$dry" ]; then
  test -f web/dist/index.html || { echo "build the web client first (make web-build)" >&2; exit 1; }
  test -s bridges/zalo/dist/bridge.cjs || { echo "build the Zalo bridge first (make zalo-bridge-build)" >&2; exit 1; }
fi
mkdir -p "$dist"

for platform in linux-amd64 linux-arm64; do
  binary=hypomnema-$platform
  if [ -n "$dry" ]; then
    echo "would build $dist/$binary and $dist/controlplane-$platform.txt ($version, $repo)"
    continue
  fi
  GOOS=${platform%-*} GOARCH=${platform#*-} CGO_ENABLED=0 \
    go build -trimpath -ldflags "$ldflags" -o "$dist/$binary" ./cmd/hypomnema
  sum=$(sha256sum "$dist/$binary")
  printf 'version=%s\nurl=https://github.com/%s/releases/download/%s/%s\nsha256=%s\n' \
    "$version" "$repo" "$version" "$binary" "${sum%% *}" > "$dist/controlplane-$platform.txt"
done

cp third_party/codex/LICENSE "$dist/third_party-codex-LICENSE"
cp third_party/codex/NOTICE "$dist/third_party-codex-NOTICE"
cp third_party/omniroute/LICENSE "$dist/third_party-omniroute-LICENSE"
cp third_party/omniroute/NOTICE "$dist/third_party-omniroute-NOTICE"
