#!/usr/bin/env bash
# Generates shell completions and man pages that GoReleaser packs into release
# archives and the Homebrew cask installs.
set -euo pipefail

cd "$(dirname "$0")/.."

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

go build -o "$tmp/hangar" ./cmd/hangar

rm -rf completions manpages
mkdir -p completions manpages
for shell in bash zsh fish; do
  "$tmp/hangar" completion "$shell" >"completions/hangar.$shell"
done
"$tmp/hangar" docs man --dir manpages
gzip -9n manpages/*.1 # -n keeps archives reproducible
