# Get started

fazai runs as a small daemon in your Wayland session. You press a key and speak. [Hex](https://github.com/anomalyco/hex) turns your voice into text on your own machine, and Claude Code, logged in with your Claude subscription, does the task on screen.

This page takes you from nothing to your first request in about ten minutes.

## What you need

- **A wlroots-style Wayland compositor.** fazai is built for [niri](https://github.com/YaLTeR/niri). sway, Hyprland, river and other compositors with screencopy and the virtual pointer and keyboard protocols work too. GNOME and KDE don't offer those protocols yet, so fazai can't run there.
- **[Hex](https://github.com/anomalyco/hex)** for dictation. fazai starts it with `hex start` if it isn't running.
- **Claude Code** (the `claude` command), logged in with a Claude subscription (Pro or Max). fazai never uses an API key.
- **GTK 4 and gtk4-layer-shell**, which draw the capsule.
- **Your user in the `input` group**, so fazai can notice when you touch the mouse or keyboard and stop at once. See [step 3](#_3-let-fazai-see-when-you-take-over).

Optional, for some of what Claude can do:

| package | what it adds |
|---|---|
| `wl-clipboard` | reading and setting the clipboard |
| `xdg-utils` | opening links in your browser |
| `gtk3` (for `gtk-launch`) | launching apps by name |
| `at-spi2-core` | reading buttons and fields by name from the accessibility tree |

## 1. Install fazai

### Arch Linux

Download the package from the [latest release](https://github.com/nathabonfim59/fazai/releases/latest) and install it:

```bash
sudo pacman -U fazai-0.1.0-1-x86_64.pkg.tar.zst
```

To build from the latest `main` instead, use the `fazai-git` recipe in the repository:

```bash
git clone https://github.com/nathabonfim59/fazai
cd fazai/packaging
makepkg -si
```

Either way you get `/usr/bin/fazai`, a systemd user unit, a launcher and the niri key bindings at `/usr/share/doc/fazai/niri-binds.kdl`. Nothing starts on its own.

### Other distributions

Each release also has a `fazai-<version>-linux-amd64.tar.gz` with the same files under `usr/`. Install GTK 4 and gtk4-layer-shell from your distribution first. Or build it yourself with Go 1.27:

```bash
git clone https://github.com/nathabonfim59/fazai
cd fazai
make build          # bin/fazai
./bin/fazai --demo  # a scripted demo of the capsule, no Hex or Claude needed
```

## 2. Log in to Claude Code

```bash
claude auth login
```

Choose your Claude subscription, not an API key. If an `ANTHROPIC_API_KEY` is set in your environment, fazai removes it before starting Claude, so the work is always billed to your plan.

## 3. Let fazai see when you take over

```bash
sudo usermod -aG input "$USER"
```

Log out and back in. fazai only watches for activity on your mouse and keyboard so it can pause; it never records what you type. You can turn this requirement off in [Settings](./settings.md), but then fazai can't stop when you grab the mouse.

## 4. Start the daemon

```bash
systemctl --user enable --now fazai
```

Or run `fazai` in a terminal inside your session to watch its log.

## 5. Bind the keys

In niri, add these inside the `binds {}` section of `~/.config/niri/config.kdl` (pick other keys if these are taken):

```kdl
Mod+Alt+Space hotkey-overlay-title="fazai: talk" { spawn "fazai" "ctl" "talk"; }
Mod+Alt+Return hotkey-overlay-title="fazai: type" { spawn "fazai" "ctl" "show" "hud"; }
```

niri runs a bind when the key goes down, never when it comes up, so talking is a toggle: press once to start, again to send.

On sway, the same commands go in `bindsym` lines:

```
bindsym Mod4+Mod1+space exec fazai ctl talk
bindsym Mod4+Mod1+Return exec fazai ctl show hud
```

## 6. Check the setup

```bash
fazai doctor
```

```
  ok    Claude Code        Logged in with a Claude subscription (max)
  ok    Hex                Hex API socket reachable
  ok    Takeover detection Keyboard and mouse can be watched
  ok    Virtual input      Compositor offers virtual pointer and keyboard
  ok    Screen capture     Compositor offers screen capture
  ok    Accessibility bus  Accessibility bus reachable
```

Anything not `ok` comes with the fix. [Troubleshooting](./troubleshooting.md) explains each one. The same checks are on the Setup page of the fazai window (`fazai ctl show window`).

## 7. Ask for something

Press `Mod+Alt+Space` and say, for example, *“open the Downloads folder and sort it by date”*. Press it again to send. The capsule shows each step as Claude works. [Using fazai](./using.md) covers the rest.
