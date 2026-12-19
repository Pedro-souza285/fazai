# Troubleshooting

Start with `fazai doctor`. It runs six checks and prints a fix for each one that fails. The Setup page of the window shows the same checks.

## Claude Code

| doctor says | fix |
|---|---|
| Claude Code isn't installed | Install Claude Code and make sure `claude` is on your `PATH`, then run `claude auth login`. |
| Claude Code isn't logged in | Run `claude auth login` and choose your Claude subscription. |
| Claude Code uses an API key, not a Claude subscription | Log in again with `claude auth login` and pick the subscription. fazai only runs on a subscription. |
| Claude Code is set up for another provider | Bedrock, Vertex or a custom base URL is configured for `claude`. Remove it for your user, then log in with your subscription. |
| Claude Code didn't answer in time | Run `claude auth status` in a terminal to see what it's waiting for (often an update or a login prompt). |

## Hex

| doctor says | fix |
|---|---|
| Hex isn't running | Start Hex. The daemon also tries `hex start` when you press the talk key. |
| Hex's local API isn't answering | Restart Hex. If it keeps happening, update Hex. |
| Couldn't read Hex's local API file | Check that your user can read Hex's data folder (`~/.local/share/hex`). |

If dictation works but the words are wrong, set a **Language hint** in [Settings](./settings.md).

## Takeover detection

| doctor says | fix |
|---|---|
| Can't read the keyboard and mouse | `sudo usermod -aG input "$USER"`, then log out and back in. `groups` should list `input`. |
| No physical keyboard and mouse found to watch | Connect them. On a machine you only reach remotely, turn off **Require takeover detection** in Settings, knowing fazai then can't stop when you grab the mouse. |

## Compositor

| doctor says | fix |
|---|---|
| No Wayland session found | Run fazai inside your Wayland session. With systemd, check that your compositor exports `WAYLAND_DISPLAY` to the user manager (niri does through `niri.service`). |
| The compositor can't capture the screen | Your compositor lacks wlr-screencopy. GNOME and KDE don't offer it yet; use niri, sway or another wlroots compositor. |
| Compositor has no virtual input | Same: fazai needs the virtual pointer and keyboard protocols. |
| The accessibility bus isn't available | Optional. Start `at-spi2-core` so Claude can find buttons by name. fazai works from screenshots without it. |

## Common problems

**The capsule doesn't appear.** Check the daemon is running (`systemctl --user status fazai`) and that your key binding runs `fazai ctl talk`. Try it in a terminal: an error there names the problem.

**Clicks land in the wrong place.** Take a fresh screenshot by asking again; windows that moved since the last look throw clicks off. If it happens on every click under a scaled or rotated output, open an issue with your output setup (`niri msg outputs` or `swaymsg -t get_outputs`).

**The capsule doesn't take keyboard focus.** On niri, a capsule that was already open may need a click before it takes the keyboard. Esc and the buttons still work with the mouse.

**Emoji go missing when fazai types in a browser.** fazai types text the way an input method does when the focused field supports it, which carries any character. If you run an input method of your own (fcitx5, IBus), the compositor gives it that role and fazai types with key presses instead, and Chromium-based apps (Chrome, Helium, Electron) drop emoji typed as keys. Ask Claude to paste the text instead.

**Nothing happens after “Approval needed”.** The capsule is waiting for you: press Enter or **Allow**, or `fazai ctl approve`.

## Logs

```bash
journalctl --user -u fazai -f
```

For GTK and GLib detail, run with `FAZAI_DEBUG=1 G_MESSAGES_DEBUG=all` (see [Settings](./settings.md#environment)).

Still stuck? [Open an issue](https://github.com/nathabonfim59/fazai/issues) with the `fazai doctor` output and the log.
