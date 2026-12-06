#!/bin/sh
set -eu

if [ -d /run/secrets ]; then
  for f in /run/secrets/*; do
    [ -f "$f" ] || continue
    n=${f##*/}
    case "$n" in
      *[!A-Za-z0-9_]*) continue ;;
    esac
    v=$(cat "$f")
    [ -n "$v" ] || continue
    export "$n=$v"
  done
fi

if [ -n "${PSBX_PROXY:-}" ]; then
  export HTTP_PROXY="$PSBX_PROXY"
  export HTTPS_PROXY="$PSBX_PROXY"
  export http_proxy="$PSBX_PROXY"
  export https_proxy="$PSBX_PROXY"
  export NO_PROXY="localhost,127.0.0.1,::1"
  export no_proxy="$NO_PROXY"
fi

if [ -f "${PSBX_CA:-/psbx/ca.pem}" ]; then
  cp "$PSBX_CA" /usr/local/share/ca-certificates/psbx-ca.crt 2>/dev/null \
    && update-ca-certificates >/dev/null 2>&1 || true
fi

if [ "${PSBX_CLONE:-0}" = "1" ] && [ -d /run/sandbox/source ]; then
  target="${PSBX_WORKDIR:-/home/agent/workspace}"
  if [ -z "$(ls -A "$target" 2>/dev/null)" ]; then
    mkdir -p "$(dirname "$target")"
    if git -c safe.directory='*' clone -q /run/sandbox/source "$target"; then
      [ "$(id -u)" = "0" ] && chown -R 1000:1000 "$target"
    else
      echo "psbx: clone failed; the host repo is read-only at /run/sandbox/source" >&2
    fi
  fi
fi

if [ "${PSBX_ENGINE:-0}" = "1" ] && [ "$(id -u)" = "0" ]; then
  mkdir -p /run/podman
  env -u CONTAINER_HOST -u DOCKER_HOST podman system service --time=0 unix:///run/podman/podman.sock >/tmp/engine.log 2>&1 &
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    [ -S /run/podman/podman.sock ] && break
    sleep 0.3
  done
  chmod 0666 /run/podman/podman.sock 2>/dev/null || true
fi

if [ "${PSBX_SSH:-0}" = "1" ]; then
  mkdir -p /run/sshd 2>/dev/null || true
  command -v ssh-keygen >/dev/null 2>&1 && ssh-keygen -A >/dev/null 2>&1 || true
  "$(command -v sshd || echo /usr/sbin/sshd)" -p 22 \
      -o PasswordAuthentication=no \
      -o KbdInteractiveAuthentication=no \
      -o PermitRootLogin=no \
      -o PubkeyAuthentication=yes \
      -o AuthorizedKeysFile=.ssh/authorized_keys \
      -o UsePAM=no \
      -o AllowTcpForwarding=yes \
      -o X11Forwarding=no 2>/dev/null \
    || echo "psbx: sshd failed to start; exec/cp unavailable in this sandbox" >&2
fi

if [ "$#" -eq 0 ]; then
  set -- bash -l
fi

if [ "$(id -u)" = "0" ] && [ "${PSBX_NO_DROP:-0}" != "1" ]; then
  export HOME=/home/agent
  exec setpriv --reuid=1000 --regid=1000 --clear-groups --inh-caps=-all -- "$@"
fi

exec "$@"
