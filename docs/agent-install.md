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
command -v claude codex opencode hex 2>/dev/null
id -nG
```

fazai needs a Wayland session on niri, sway, Hyprland, river or another wlroots-style compositor. **Stop if the desktop is GNOME or KDE**: tell the user fazai doesn't support them yet.

Ask which agent the user wants if one isn't already set up. Claude Code is the default. Codex and OpenCode are alternatives.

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

The user logs in to the agent themselves. Never ask for the account or key.

| agent | what the user needs |
|---|---|
| Claude Code (default) | Install it from https://claude.com/claude-code if `claude` is missing, then run `claude auth login` and choose the Claude subscription, not an API key. |
| Codex | A stable Codex 0.177.4 or newer. Before login, set `cli_auth_credentials_store = "file"` in the normal Codex config (`~/.codex/config.toml`, or `$CODEX_HOME/config.toml` when `CODEX_HOME` is used), then run `codex login` and sign in with ChatGPT. Never edit credential files or keyring entries directly. Keyring-only and API-key logins don't pass fazai's check. fazai runs Codex with strict configuration and fails closed on unsupported options. |
| OpenCode | A stable OpenCode 2.2.6 or newer. Run `opencode auth login` and store a provider account as OAuth or as a key in OpenCode. A key only present in the environment doesn't count, and external secret-store references aren't supported. |

Other prerequisites:

- **Hex**: if `hex` is missing, point the user to https://github.com/anomalyco/hex.
- **input group**: if `id -nG` lacks `input`, ask the user to run `sudo usermod -aG input "$USER"` and to log out and back in later.
- Optional: `wl-clipboard`, `xdg-utils`, `gtk3` (for `gtk-launch`), `at-spi2-core`. Offer them; install only what the user agrees to.
- Optional: the [browser extension](./browser.md) makes browser tasks faster and more reliable. fazai can use ordinary desktop tools in web pages without it.

## 4. Start the daemon

```bash
systemctl --user enable --now fazai
```

(If fazai was built from source, run `fazai` inside the session instead, or write a user unit like `packaging/fazai.service` with the right path.)

Open Settings with `fazai ctl show window`, choose the agent the user requested, and save before verifying. Without that choice fazai keeps the Claude Code default.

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

Report each line to the user. The first check is for the selected agent. Every required check should say `ok`. The accessibility bus and browser extension are optional and may only warn. For anything else, give the fix the doctor prints. Then tell the user to press their talk key and ask for something small, like “open the file manager”.
