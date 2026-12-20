#!/bin/bash
# Run a command in fazai's Arch Linux CI container (GTK 4 + gtk4-layer-shell + sway + niri), with
# the Go module and build caches kept in ~/.fz-go so repeated runs are warm. On an Arch host with
# the dependencies installed, it runs the command directly.
#   scripts/ci.sh make check
#   scripts/ci.sh go test ./internal/ui/...
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ -z "${FAZAI_CI_CONTAINER:-}" ]] && [[ -f /etc/arch-release ]] && pkg-config --exists gtk4-layer-shell-0 2>/dev/null; then
  exec "$@"
fi
image=fazai-ci:latest
docker=(docker)
if ! docker info >/dev/null 2>&1; then docker=(sudo docker); fi
if ! "${docker[@]}" image inspect "$image" >/dev/null 2>&1; then
  "${docker[@]}" build -q -t "$image" - <<'DOCKERFILE' >/dev/null
FROM archlinux:latest
RUN pacman -Syu --noconfirm --needed go gtk4 gtk4-layer-shell at-spi2-core gobject-introspection sway niri wev grim \
      base-devel git python pkgconf inter-font noto-fonts mesa xorg-server-xvfb && pacman -Scc --noconfirm
ENV GOPATH=/fz-go GOCACHE=/fz-go/cache GOFLAGS=-buildvcs=false
DOCKERFILE
fi
mkdir -p "$HOME/.fz-go"
# The container runs as the caller's uid, which the image doesn't know; tools like
# dbus-run-session refuse a uid without a passwd entry, so mount minimal passwd/group files.
ids="$HOME/.fz-go/ids"
mkdir -p "$ids"
printf 'root:x:0:0::/root:/bin/sh\nbuilder:x:%d:%d::/tmp:/bin/sh\n' "$(id -u)" "$(id -g)" >"$ids/passwd"
printf 'root:x:0:\nbuilder:x:%d:\n' "$(id -g)" >"$ids/group"
exec "${docker[@]}" run --rm -i -v "$PWD:/src" -v "$HOME/.fz-go:/fz-go" -w /src -e FAZAI_CI_CONTAINER=1 \
  -v "$ids/passwd:/etc/passwd:ro" -v "$ids/group:/etc/group:ro" \
  --user "$(id -u):$(id -g)" -e HOME=/tmp "$image" "$@"
