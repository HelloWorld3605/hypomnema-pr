#!/bin/sh
# Installs Bun, pinned by version and checksum, into ~/.local of the user who runs it (issue #1706): OpenCode Free's
# relay (opencode-free-relay.ts) runs under it, since the free tier answers only Bun's fetch (OmniRoute
# scripts/ops/opencode-free-relay.ts; issue #1706's live check with Bun 1.4.5). setup-controlplane.sh runs it as the
# control plane's user. Bun goes to ~/.local/lib/bun-<version>/bun, linked as ~/.local/bin/bun; a run whose pin did not
# change installs nothing. To move the pin, take the two sums from the release's SHASUMS256.txt.
set -eu

version=1.4.5

case "$(uname -m)" in
  x86_64 | amd64)
    asset=bun-linux-x64
    sum=94559b3b528995a49452f9f2404cec74f2efd7d06e0a000a8cd214b02c3666eb
    ;;
  aarch64 | arm64)
    asset=bun-linux-aarch64
    sum=18656a3bf0ea5641f5796ae4213b75255579a70a0fded2f337933785568cdf84
    ;;
  *)
    echo "Bun has no Linux build for $(uname -m)" >&2
    exit 1
    ;;
esac

dest="$HOME/.local/lib/bun-$version"

if [ ! -x "$dest/bun" ] || [ "$("$dest/bun" --version 2>/dev/null)" != "$version" ]; then
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT

  curl -fsSL -o "$work/bun.zip" "https://github.com/oven-sh/bun/releases/download/bun-v$version/$asset.zip"
  echo "$sum  $work/bun.zip" | sha256sum -c - >/dev/null || {
    echo "the Bun download does not match its pinned checksum" >&2
    exit 1
  }

  if command -v unzip >/dev/null; then
    unzip -q "$work/bun.zip" -d "$work"
  else
    python3 -m zipfile -e "$work/bun.zip" "$work"
  fi

  mkdir -p "$dest"
  install -m 0755 "$work/$asset/bun" "$dest/bun"
fi

mkdir -p "$HOME/.local/bin"
ln -sfn "$dest/bun" "$HOME/.local/bin/bun"
echo "bun $("$HOME/.local/bin/bun" --version) at $HOME/.local/bin/bun"
