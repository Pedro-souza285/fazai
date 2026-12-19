# Install with an agent

This page is written for a coding agent (Claude Code, Codex and the like) installing fazai for its user. A person can follow it too. Read it all before running anything.

## Rules

- **Never ask for or type the user's password.** Commands that need `sudo` are shown to the user to run themselves.
- Ask before installing packages or changing the compositor configuration.
- Don't run `fazai ctl talk` or `ask` to test: that would let an AI act on the user's desktop while you are driving it. `fazai doctor` and `fazai --demo` are safe.
- Stop and report if a step fails. Don't work around a failed check.

## 1. Check the system

```bash
echo "$XDG_SESSION_TYPE $XDG_CURRENT_DESKTOP"
command -v niri sway Hyprland 2>/dev/null
command -v claude hex 2>/dev/null
id -nG
```

fazai needs a Wayland session on niri, sway, Hyprland, river or another wlroots-style compositor. **Stop if the desktop is GNOME or KDE**: tell the user fazai doesn't support them yet.

## 2. Install the package

On Arch Linux, download the newest `fazai-*-x86_64.pkg.tar.zst` from https://github.com/nathabonfim59/fazai/releases/latest and ask the user to run:

```bash
sudo pacman -U ./fazai-*-x86_64.pkg.tar.zst
```

Elsewhere, build from source (needs Go 1.27, pkgconf, GTK 4 and gtk4-layer-shell development files):

```bash
git clone https://github.com/nathabonfim59/fazai
cd fazai && make build
```

and put `bin/fazai` on the user's `PATH`.

## 3. Prerequisites

- **Claude Code**: if `claude` is missing, point the user to https://claude.com/claude-code. They log in themselves with `claude auth login`, choosing their Claude subscription (not an API key).
- **Hex**: if `hex` is missing, point the user to https://github.com/anomalyco/hex.
- **input group**: if `id -nG` lacks `input`, ask the user to run `sudo usermod -aG input "$USER"` and to log out and back in later.
- Optional: `wl-clipboard`, `xdg-utils`, `gtk3` (for `gtk-launch`), `at-spi2-core`. Offer them; install only what the user agrees to.

## 4. Start the daemon

```bash
systemctl --user enable --now fazai
```

(If fazai was built from source, run `fazai` inside the session instead, or write a user unit like `packaging/fazai.service` with the right path.)

## 5. Key bindings

Show the user the bindings and ask before editing their config. For niri, inside `binds {}` in `~/.config/niri/config.kdl`:

```kdl
Mod+Alt+Space hotkey-overlay-title="fazai: talk" { spawn "fazai" "ctl" "talk"; }
Mod+Alt+Return hotkey-overlay-title="fazai: type" { spawn "fazai" "ctl" "show" "hud"; }
```

Check the keys aren't already bound. Then `niri validate` and let niri reload. For sway, `bindsym` lines running the same commands.

## 6. Verify

```bash
fazai doctor
```

Report each line to the user. Every check should say `ok`, except the accessibility bus, which is optional. For anything else, give the fix the doctor prints. Then tell the user to press their talk key and ask for something small, like “open the file manager”.
