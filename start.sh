#!/usr/bin/env bash
# Start CLIProxyAPI locally, exposing the ChatGPT Codex subscription as an
# OpenAI-compatible endpoint.
#
#   ./start.sh          run in the foreground (Ctrl-C to stop)
#   ./start.sh -d       run detached; logs to run/server.log, pid in run/server.pid
#   ./start.sh stop     stop a detached instance
#
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$ROOT"

BIN="$ROOT/cli-proxy-api"
CONFIG="$ROOT/config.yaml"
RUN_DIR="$ROOT/run"
LOG="$RUN_DIR/server.log"
PIDFILE="$RUN_DIR/server.pid"

running_pid() {
  [[ -f "$PIDFILE" ]] || return 1
  local pid
  pid="$(cat "$PIDFILE")"
  kill -0 "$pid" 2>/dev/null || return 1
  echo "$pid"
}

if [[ "${1:-}" == "stop" ]]; then
  if pid="$(running_pid)"; then
    kill "$pid"
    rm -f "$PIDFILE"
    echo "stopped (pid $pid)"
  else
    rm -f "$PIDFILE"
    echo "not running"
  fi
  exit 0
fi

if [[ ! -f "$CONFIG" ]]; then
  echo "error: $CONFIG not found (copy config.example.yaml and set api-keys)" >&2
  exit 1
fi

# Codex credentials live under auth-dir; without one every request fails at routing.
AUTH_DIR="$(sed -n 's/^auth-dir:[[:space:]]*"\{0,1\}\([^"]*\)"\{0,1\}[[:space:]]*$/\1/p' "$CONFIG")"
AUTH_DIR="${AUTH_DIR/#\~/$HOME}"
AUTH_DIR="${AUTH_DIR:-$HOME/.cli-proxy-api}"
if ! compgen -G "$AUTH_DIR/codex-*.json" > /dev/null; then
  echo "error: no Codex credential in $AUTH_DIR" >&2
  echo "       run: ./cli-proxy-api --codex-login" >&2
  exit 1
fi

# Rebuild when the binary is missing or older than any tracked Go source.
if [[ ! -x "$BIN" ]] || [[ -n "$(find cmd internal sdk -name '*.go' -newer "$BIN" -print -quit 2>/dev/null)" ]]; then
  echo "building cli-proxy-api ..."
  go build -o "$BIN" ./cmd/server
fi

if pid="$(running_pid)"; then
  echo "already running (pid $pid)"
  exit 0
fi

if [[ "${1:-}" == "-d" ]]; then
  mkdir -p "$RUN_DIR"
  nohup "$BIN" --config "$CONFIG" >> "$LOG" 2>&1 &
  echo $! > "$PIDFILE"
  sleep 2
  if pid="$(running_pid)"; then
    echo "started (pid $pid), logs: $LOG"
  else
    echo "failed to start, see $LOG" >&2
    tail -20 "$LOG" >&2 || true
    exit 1
  fi
else
  exec "$BIN" --config "$CONFIG"
fi
