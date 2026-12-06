#!/usr/bin/env bash
set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PREFIX="${PREFIX:-$HOME/.local}"
BINDIR="$PREFIX/bin"
LINK=0
SKIP_BUILD=0

while [ $# -gt 0 ]; do
  case "$1" in
    --prefix) PREFIX="$2"; BINDIR="$PREFIX/bin"; shift 2 ;;
    --link) LINK=1; shift ;;
    --no-build) SKIP_BUILD=1; shift ;;
    -h|--help)
      cat <<'USAGE'
install.sh [options]

  --prefix DIR   install the binary under DIR/bin (default ~/.local)
  --link         build into the checkout and symlink it (dev mode)
  --no-build     install an already built ./psbx

Builds a static binary (CGO_ENABLED=0) with the guest Containerfile, entrypoint
and kits embedded, then installs it as a single file. Idempotent, never sudo.
USAGE
      exit 0 ;;
    *) printf 'unknown option: %s\n' "$1" >&2; exit 1 ;;
  esac
done

ok()   { printf '  ok    %s\n' "$*"; }
warn() { printf '  warn  %s\n' "$*" >&2; }
step() { printf '\n%s\n' "$*"; }

step "host dependencies"
MISSING=0
for c in podman; do
  if command -v "$c" >/dev/null; then ok "$c"; else warn "$c missing — required"; MISSING=1; fi
done
if command -v krun >/dev/null; then
  ok "krun runtime ($(command -v krun))"
else
  warn "krun runtime missing — microVM isolation needs it:"
  warn "  sudo pacman -S --needed krun libkrunfw5"
fi
if [ -e /dev/kvm ]; then ok "/dev/kvm"; else warn "/dev/kvm missing — enable virtualization in BIOS"; fi
[ "$MISSING" = 1 ] && { printf '\naborting: install podman first\n' >&2; exit 1; }

step "build"
BIN="$SRC/psbx"
if [ "$SKIP_BUILD" = 1 ] && [ -x "$BIN" ]; then
  ok "using existing $BIN"
else
  command -v go >/dev/null || { printf 'go toolchain required to build\n' >&2; exit 1; }
  ( cd "$SRC" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$BIN" . )
  ok "static binary ($(du -h "$BIN" | cut -f1))"
fi

step "install"
mkdir -p "$BINDIR"
if [ "$LINK" = 1 ]; then
  ln -sfn "$BIN" "$BINDIR/psbx"
  ok "$BINDIR/psbx -> $BIN"
else
  install -m 0755 "$BIN" "$BINDIR/psbx"
  ok "$BINDIR/psbx"
fi
case ":$PATH:" in
  *":$BINDIR:"*) ok "$BINDIR on PATH" ;;
  *) warn "$BINDIR is not on your PATH — add it to your shell rc" ;;
esac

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

Anything reported FAIL above needs a package install; psbx never runs sudo.
EOF
