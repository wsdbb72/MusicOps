#!/bin/sh
# Built-in Apple Music wrapper control script for the MusicOps runtime.
#
# The core starts the bundled wrapper automatically on loopback; this script
# is the auditable manual control entry (start|stop|restart|status|
# healthcheck). It refuses non-loopback listen addresses, never prints tokens
# or cookies, and leaves the core fully functional when no APK is present.
set -eu
umask 077

BIN="${MUSICOPS_WRAPPER_BIN:-/opt/musicops/apple-music-wrapper}"
LISTEN="${MUSICOPS_WRAPPER_LISTEN:-127.0.0.1:18080}"
APK_PATH="${MUSICOPS_WRAPPER_APK_PATH:-/config/profile/state/native/applemusic-wrapper/apple-music.apk}"
PID_FILE="${MUSICOPS_WRAPPER_PID_FILE:-${HOME:-/config/home}/.apple-music-wrapper.pid}"
LOG_FILE="${MUSICOPS_WRAPPER_LOG_FILE:-${HOME:-/config/home}/apple-music-wrapper.log}"

case "$LISTEN" in
  127.0.0.1:*|localhost:*|\[::1\]:*) ;;
  *)
    echo "apple-music-wrapperctl: LISTEN must be a loopback address" >&2
    exit 1
    ;;
esac

export MUSICOPS_WRAPPER_LISTEN="$LISTEN"
export MUSICOPS_WRAPPER_APK_PATH="$APK_PATH"

is_running() {
  [ -f "$PID_FILE" ] || return 1
  pid="$(cat "$PID_FILE" 2>/dev/null || true)"
  case "$pid" in
    ''|*[!0-9]*) return 1 ;;
  esac
  kill -0 "$pid" 2>/dev/null
}

case "${1:-}" in
  start)
    [ -x "$BIN" ] || { echo "apple-music-wrapperctl: wrapper binary is missing" >&2; exit 1; }
    if is_running; then
      exit 0
    fi
    mkdir -p "$(dirname "$PID_FILE")" "$(dirname "$LOG_FILE")"
    "$BIN" --listen "$LISTEN" >>"$LOG_FILE" 2>&1 &
    echo "$!" > "$PID_FILE"
    ;;
  stop)
    if is_running; then
      pid="$(cat "$PID_FILE")"
      kill "$pid" 2>/dev/null || true
      i=0
      while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 20 ]; do
        sleep 0.25
        i=$((i + 1))
      done
      kill -9 "$pid" 2>/dev/null || true
    fi
    rm -f "$PID_FILE"
    ;;
  restart)
    "$0" stop
    "$0" start
    ;;
  status)
    if is_running; then
      echo "running"
      exit 0
    fi
    echo "stopped"
    exit 3
    ;;
  healthcheck)
    [ -x "$BIN" ] || exit 1
    exec "$BIN" --healthcheck
    ;;
  *)
    echo "usage: $0 start|stop|restart|status|healthcheck" >&2
    exit 2
    ;;
esac
