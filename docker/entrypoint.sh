#!/bin/sh
# MusicOps container entrypoint: Go core only, no Python.
#
# - Generates /config/web-password (32 characters, 0600) on first boot
#   and reuses it on restart, so the WebUI password survives restarts.
#   MUSICOPS_WEB_PASSWORD_FILE points at an existing mounted file instead.
# - Exports MUSICOPS_APP_PASSWORD for the core (Basic auth
#   musicops/<password>), the vault key location, and a persistent HOME.
# - Prepends /opt/musicops/tools to PATH so the core finds bundled tools
#   via exec.LookPath (ffmpeg/ffprobe themselves come from the image's
#   /usr/bin, installed by apt).
# - execs the core; tini (PID 1) forwards SIGTERM and the core shuts
#   down gracefully on its own, so there is no supervisor loop here.
set -eu
umask 077

PASSWORD_FILE="${MUSICOPS_WEB_PASSWORD_FILE:-/config/web-password}"
EXTERNAL_PASSWORD_FILE=0
if [ -n "${MUSICOPS_WEB_PASSWORD_FILE:-}" ]; then
  EXTERNAL_PASSWORD_FILE=1
fi
PROFILE=/config/profile
STATE_DIR="$PROFILE/state/native"
BACKUP_DIR="$PROFILE/state/native-backup"

mkdir -p "$STATE_DIR" "$BACKUP_DIR" /config/keys /config/home

if [ -L "$PASSWORD_FILE" ]; then
  echo "entrypoint: $PASSWORD_FILE must not be a symlink" >&2
  exit 1
fi

if [ ! -f "$PASSWORD_FILE" ]; then
  if [ "$EXTERNAL_PASSWORD_FILE" = "1" ]; then
    # A mounted read-only password file is the operator's own secret: never
    # try to create it here, just say it is missing.
    echo "entrypoint: MUSICOPS_WEB_PASSWORD_FILE=$PASSWORD_FILE does not exist; mount an existing single-line password file or unset the variable" >&2
    exit 1
  fi
  tmp="$(mktemp "${PASSWORD_FILE}.XXXXXX")"
  trap 'rm -f "$tmp"' EXIT
  if [ -L "$tmp" ]; then
    echo "entrypoint: temporary password path unexpectedly became a symlink" >&2
    exit 1
  fi
  # 24 random bytes -> exactly 32 base64 characters, no padding.
  openssl rand -base64 24 > "$tmp"
  chmod 0600 "$tmp"
  mv -f "$tmp" "$PASSWORD_FILE"
  trap - EXIT
  echo '首次启动：网页登录用户 musicops，密码保存在 /config/web-password。'
fi

# First line only; the file is a single line by construction.
IFS= read -r PASSWORD < "$PASSWORD_FILE" || true
if [ "${#PASSWORD}" -lt 16 ]; then
  echo "entrypoint: $PASSWORD_FILE holds a password shorter than 16 characters; the Go core requires MUSICOPS_APP_PASSWORD of 16+ characters" >&2
  exit 1
fi
export MUSICOPS_APP_PASSWORD="$PASSWORD"
unset PASSWORD

export MUSICOPS_VAULT_KEY_FILE=/config/keys/vault.key
export HOME=/config/home
export XDG_DATA_HOME=/config/home/.local/share

case ":$PATH:" in
  *":/opt/musicops:"*) ;;
  *) PATH="/opt/musicops:$PATH" ;;
esac
case ":$PATH:" in
  *":/opt/musicops/tools:"*) ;;
  *) PATH="/opt/musicops/tools:$PATH" ;;
esac
export PATH

# Optional Apple Music wrapper: starts when explicitly enabled or when an
# account/decrypt upstream is configured and no external wrapper URL was
# supplied. Loopback inside this container; never publishes another port.
# Missing credentials leave the core untouched.
if [ -x /opt/musicops/apple-music-wrapper ]; then
  start_wrapper=0
  if [ "${MUSICOPS_WRAPPER_ENABLED:-0}" = "1" ]; then
    start_wrapper=1
  fi
  if [ -z "${MUSICOPS_GAMDL_WRAPPER_URL:-}" ] && { [ -n "${MUSICOPS_WRAPPER_ACCOUNT_URL:-}" ] || [ -n "${MUSICOPS_WRAPPER_DECRYPT_URL:-}" ]; }; then
    start_wrapper=1
  fi
  if [ "$start_wrapper" = "1" ]; then
    /opt/musicops/apple-music-wrapper --listen "${MUSICOPS_WRAPPER_INTERNAL_LISTEN:-127.0.0.1:8090}" &
    if [ -z "${MUSICOPS_GAMDL_WRAPPER_URL:-}" ]; then
      export MUSICOPS_GAMDL_WRAPPER_URL="http://127.0.0.1:8090"
    fi
  fi
fi

exec musicops --state-dir "$STATE_DIR" --backup-dir "$BACKUP_DIR" --listen 0.0.0.0:8080
