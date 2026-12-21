#!/bin/sh
# Apple Music wrapper sidecar entrypoint. Credentials are supplied only
# through the environment and are never printed or written to disk.
set -eu
umask 077

if [ ! -x /opt/musicops/apple-music-wrapper ]; then
  echo "apple-music-wrapper: binary missing" >&2
  exit 1
fi

if [ -z "${MUSICOPS_WRAPPER_LISTEN:-}" ]; then
  export MUSICOPS_WRAPPER_LISTEN=0.0.0.0:18080
fi

# Refuse to start on a public bind address configured by mistake.
case "$MUSICOPS_WRAPPER_LISTEN" in
  127.0.0.1:*|localhost:*|\[::1\]:*|0.0.0.0:*|10.*|192.168.*|172.1[6-9].*|172.2[0-9].*|172.3[0-1].*) ;;
  *)
    echo "apple-music-wrapper: MUSICOPS_WRAPPER_LISTEN must be loopback, private or container wildcard" >&2
    exit 1
    ;;
esac

exec /opt/musicops/apple-music-wrapper
