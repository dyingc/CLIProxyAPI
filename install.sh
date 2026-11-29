#!/usr/bin/env bash
set -euo pipefail

if [[ "$(uname -s)" != Darwin || "$(id -u)" == 0 ]]; then
  echo "Run this installer as your regular macOS user from a logged-in session." >&2
  exit 1
fi

root="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$root"

case "${1:-}" in
  -h|--help) echo "Usage: ./install.sh [--config path-to-initial-config.yaml]"; exit 0 ;;
esac

build_dir="$(mktemp -d "${TMPDIR:-/tmp}/cliproxy-build.XXXXXXXX")"
trap 'rm -rf -- "$build_dir"' EXIT
go build -o "$build_dir/cli-proxy-api" ./cmd/server
go run ./cmd/install-macos --binary "$build_dir/cli-proxy-api" "$@"
