#!/usr/bin/env bash
set -euo pipefail

case "${1:-}" in
  -h|--help) echo "Usage: ./restart.sh [--rotate-key]"; exit 0 ;;
  ""|--rotate-key) ;;
  *) echo "Usage: ./restart.sh [--rotate-key]" >&2; exit 2 ;;
esac

if [[ "$#" -gt 1 || "$(uname -s)" != Darwin || "$(id -u)" == 0 ]]; then
  echo "Run ./restart.sh as your regular macOS user from a logged-in session." >&2
  exit 1
fi

root="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$root"
exec go run ./cmd/install-macos --restart "$@"
