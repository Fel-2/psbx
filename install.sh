#!/usr/bin/env bash
set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PREFIX="${PREFIX:-$HOME/.local}"
BINDIR="$PREFIX/bin"
LIBDIR="$PREFIX/share/psbx"
LINK=0

while [ $# -gt 0 ]; do
  case "$1" in
    --prefix) PREFIX="$2"; BINDIR="$PREFIX/bin"; LIBDIR="$PREFIX/share/psbx"; shift 2 ;;
    --link) LINK=1; shift ;;
    -h|--help)
      cat <<'USAGE'
install.sh [options]

  --prefix DIR   install under DIR (default ~/.local)
  --link         symlink the tree back to this checkout (dev mode)

Idempotent. Never runs sudo. Installs tooling only; it does not change
sandbox or podman state, and it only writes ~/.config/psbx/config.toml
if that file is missing.
USAGE
      exit 0 ;;
    *) printf 'unknown option: %s\n' "$1" >&2; exit 1 ;;
  esac
done

ok()   { printf '  ok    %s\n' "$*"; }
skip() { printf '  skip  %s\n' "$*"; }
warn() { printf '  warn  %s\n' "$*" >&2; }
step() { printf '\n%s\n' "$*"; }

place() {
  local src="$1" dst="$2" mode="${3:-0644}"
  mkdir -p "$(dirname "$dst")"
  if [ "$LINK" = 1 ]; then
    ln -sfn "$src" "$dst"
  else
    install -m "$mode" "$src" "$dst"
  fi
}

step "dependencies"
MISSING=0
for c in python3 podman; do
  if command -v "$c" >/dev/null; then ok "$c"; else warn "$c missing — required"; MISSING=1; fi
done
if command -v krun >/dev/null; then
  ok "krun runtime ($(command -v krun))"
else
  warn "krun runtime missing — microVM isolation needs it:"
  warn "  sudo pacman -S --needed krun"
fi
if [ -e /dev/kvm ]; then ok "/dev/kvm"; else warn "/dev/kvm missing — enable virtualization in BIOS"; fi
python3 - <<'PY' 2>/dev/null || warn "python3 < 3.11: tomllib unavailable"
import sys, tomllib
sys.exit(0 if sys.version_info >= (3, 11) else 1)
PY
if [ "$MISSING" = 1 ]; then
  printf '\naborting: install the required tools first\n' >&2
  exit 1
fi

step "files -> $PREFIX"
mkdir -p "$BINDIR" "$LIBDIR"
place "$SRC/bin/psbx" "$BINDIR/psbx" 0755; ok "psbx"
if [ "$LINK" = 1 ]; then
  ln -sfn "$SRC/lib/psbx" "$LIBDIR/lib/psbx" 2>/dev/null || { mkdir -p "$LIBDIR/lib"; ln -sfn "$SRC/lib/psbx" "$LIBDIR/lib/psbx"; }
  ln -sfn "$SRC/images" "$LIBDIR/images"
  ln -sfn "$SRC/kits" "$LIBDIR/kits"
  ok "lib, images, kits (linked)"
else
  mkdir -p "$LIBDIR/lib/psbx" "$LIBDIR/images" "$LIBDIR/kits"
  install -m 0644 "$SRC"/lib/psbx/*.py "$LIBDIR/lib/psbx/"; ok "lib/psbx"
  install -m 0644 "$SRC"/images/entrypoint.sh "$LIBDIR/images/"; ok "images/entrypoint.sh"
  for kit in "$SRC"/kits/*.toml; do
    [ -f "$kit" ] || continue
    install -m 0644 "$kit" "$LIBDIR/kits/$(basename "$kit")"
  done
  ok "kits"
fi
case ":$PATH:" in
  *":$BINDIR:"*) ok "$BINDIR on PATH" ;;
  *) warn "$BINDIR is not on your PATH — add it to your shell rc" ;;
esac

step "config"
mkdir -p "$HOME/.config/psbx"
if [ -f "$HOME/.config/psbx/config.toml" ]; then
  skip "~/.config/psbx/config.toml exists"
elif [ -f "$SRC/seed/config.toml" ]; then
  install -m 0644 "$SRC/seed/config.toml" "$HOME/.config/psbx/config.toml"
  ok "~/.config/psbx/config.toml"
else
  skip "no seed config shipped"
fi

step "skill"
if [ -d "$HOME/.agents/skills" ]; then SKILL_HOME="$HOME/.agents/skills"; else SKILL_HOME="$HOME/.claude/skills"; fi
mkdir -p "$SKILL_HOME/psbx"
if [ "$LINK" = 1 ]; then
  rm -rf "$SKILL_HOME/psbx"; ln -sfn "$SRC/skills/psbx" "$SKILL_HOME/psbx"
else
  install -m 0644 "$SRC/skills/psbx/SKILL.md" "$SKILL_HOME/psbx/SKILL.md"
fi
ok "$SKILL_HOME/psbx"

step "host check"
"$BINDIR/psbx" doctor || true

cat <<EOF

installed psbx $("$BINDIR/psbx" --version | awk '{print $2}')

  psbx doctor                 check kvm/krun readiness
  psbx images build           build base + agent images (one-off)
  psbx run claude             microVM sandbox in the current directory
  psbx ls / exec / stop / rm  lifecycle
  psbx proxy --allow api.anthropic.com

Anything reported FAIL above needs a package install; psbx never runs sudo.
EOF
