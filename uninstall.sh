#!/usr/bin/env bash
set -euo pipefail

PREFIX="${PREFIX:-$HOME/.local}"
BINDIR="$PREFIX/bin"
LIBDIR="$PREFIX/share/psbx"

printf 'This removes psbx binaries and its skill.\n'
printf 'Sandboxes, images and secrets live in podman and are NOT touched.\n'
printf 'To delete those too: podman ps -a --filter label=psbx.sandbox\n\n'
read -r -p "continue? [y/N] " reply
case "$reply" in [yY]*) ;; *) exit 1 ;; esac

rm -f "$BINDIR/psbx"
rm -rf "$LIBDIR"
rm -rf "$HOME/.agents/skills/psbx" "$HOME/.claude/skills/psbx"
printf 'removed. config kept at %s/.config/psbx\n' "$HOME"
