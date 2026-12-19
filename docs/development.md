# Building and testing

fazai is Go 1.27 with GTK 4 through [gotk4](https://github.com/diamondburned/gotk4) and gtk4-layer-shell through a small cgo bridge. [AGENTS.md](../AGENTS.md) has the full layout, the contracts and the style rules; this page is the short version.

## Build

```bash
make build            # bin/fazai
./bin/fazai --demo    # the capsule with a scripted controller: no Hex, Claude or protocols needed
```

The first build compiles gotk4, which takes several minutes on one core. Later builds reuse the Go cache.

## Check

```bash
make check            # gofmt, vet, tests, the race set, build
```

`make check` must pass before a change is merged. Every Make target builds with `-trimpath`, so vet, test and build share one set of cached objects.

The tests run against fakes: a fake compositor speaking the Wayland wire protocol, a fake `claude` that emits stream-json, a fake Hex API and a scripted controller. They need no display.

`scripts/ci.sh` runs any command in the Arch Linux container CI uses, with GTK 4, gtk4-layer-shell, sway and niri:

```bash
scripts/ci.sh make check
```

## Live tests

Live tests are opt-in with `FAZAI_LIVE_*` variables and must **never** inject input into your real desktop. Run them in a nested niri window or a headless sway:

```bash
niri -c test.kdl &                     # a nested niri on your desktop, its own WAYLAND_DISPLAY
WAYLAND_DISPLAY=wayland-2 NIRI_SOCKET=... FAZAI_SOCKET=/tmp/fz.sock ./bin/fazai daemon
```

The UI's live scripts live in `internal/ui/testdata/` (`live-capture.sh`, `live-focus.sh`, `live-outputs.sh`, `live-niri.sh`).

## How a turn works

1. `fazai ctl talk` reaches the daemon over its socket. The daemon asks Hex's local API to record, and streams the words into the capsule.
2. On send, the daemon starts `claude -p` with stream-json in and out, no tools of its own, and an MCP configuration that runs `fazai mcp`.
3. `fazai mcp` is a thin stdio proxy back to the daemon, which runs each tool: Wayland screencopy for screenshots, virtual pointer and keyboard for input, niri or sway IPC for windows, AT-SPI for elements.
4. Every step goes on the daemon's event bus; the capsule, the overlay and the history all follow the same events.

## Releases

Pushing a `v*` tag runs `make check`, builds the Arch package and a tarball with `scripts/package-arch.sh`, and publishes a GitHub release. Versions before 1.0 are marked as pre-releases.

## Design

The capsule, window and site follow the [design system](./design.md).
