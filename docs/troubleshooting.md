# Troubleshooting

Start with `fazai doctor`. It reads your settings and checks the selected agent CLI, Hex, takeover detection, the compositor, the optional accessibility bus and the optional browser extension. The first line is Claude Code, Codex CLI or OpenCode, depending on the selected agent. The Setup page of the window shows the same checks.

## Claude Code

| doctor says | fix |
|---|---|
| Claude Code isn't installed | Install Claude Code and make sure `claude` is on your `PATH`, then run `claude auth login`. |
| Claude Code isn't logged in | Run `claude auth login` and choose your Claude subscription. |
| Claude Code uses an API key, not a Claude subscription | Log in again with `claude auth login` and pick the subscription. fazai only runs Claude on a subscription. |
| Claude Code is set up for another provider | Bedrock, Vertex or a custom base URL is configured for `claude`. Remove it for your user, then log in with your subscription. |
| Claude Code didn't answer in time | Run `claude auth status` in a terminal to see what it's waiting for (often an update or a login prompt). |

## Codex

| doctor says | fix |
|---|---|
| Codex CLI isn't installed | Install Codex and make sure `codex` is on your `PATH`, then run `codex login`. |
| Codex CLI is too old, or its version isn't supported | Update to a stable Codex 0.177.4 or newer, then run `codex login status` in a terminal. fazai runs Codex with strict configuration and fails closed on unsupported options. |
| Codex isn't logged in | Run `codex login` and sign in with ChatGPT. |
| Codex uses an API key, not a ChatGPT login | Run `codex login` and sign in with ChatGPT instead. fazai doesn't use an OpenAI key from the environment or an API-key login. |
| Codex keyring-only logins aren't supported by this check | Set `cli_auth_credentials_store = "file"` in the normal Codex config (`~/.codex/config.toml`, or `$CODEX_HOME/config.toml` when `CODEX_HOME` is used), then run `codex login` again and sign in with ChatGPT. Never edit credential files or keyring entries directly. |
| Codex CLI didn't answer in time | Run `codex login status` in a terminal to see what it's waiting for. |

## OpenCode

| doctor says | fix |
|---|---|
| OpenCode isn't installed | Install OpenCode and make sure `opencode` is on your `PATH`, then run `opencode auth login`. |
| OpenCode is too old, or its version isn't supported | Update to a stable OpenCode 2.2.6 or newer, then run `opencode auth list` in a terminal. |
| OpenCode isn't logged in | Run `opencode auth login` and connect a provider. |
| OpenCode only has credentials from the environment, not a saved login | Run `opencode auth login` and store the provider account in OpenCode. fazai never treats an environment key as an OpenCode login. |
| OpenCode only has an unsupported credential, not a saved login | Run `opencode auth login` and choose an OAuth account or a key stored in OpenCode. Credentials that only point to an external secret store aren't supported. |
| OpenCode's login has expired or soon will | Use OpenCode once so it renews the login, or run `opencode auth login` again. fazai's private copy can't renew it. |
| OpenCode didn't answer in time | Run `opencode auth list` in a terminal to see what it's waiting for. |

**A CLI works in your terminal but the service says it isn't installed.** A systemd user service doesn't read your shell's startup files, so its `PATH` is usually just `/usr/local/bin:/usr/bin`. fazai also looks in the usual per-user install folders: `~/.local/bin`, `~/.claude/local`, `~/.opencode/bin`, `~/.bun/bin`, `~/.npm-global/bin`, `~/.volta/bin` and mise's shims. If yours is somewhere else, give the service your `PATH` with `systemctl --user edit fazai`:

```ini
[Service]
Environment=PATH=%h/my/tools/bin:/usr/local/bin:/usr/bin
```

Then run `systemctl --user restart fazai`.

## Models and effort

**The OpenCode model list says image-capable models cannot be verified.** The list needs fresh metadata from models.dev to prove image input. Check the network connection and try again. If the metadata answer is malformed, too large or incomplete, try again later or update fazai. The list fails closed rather than guessing. Because startup uses the same proof, a catalog or metadata failure also stops an OpenCode session. It doesn't prove your account or the model itself is down.

**A model is missing from the list.** The list is deliberately positive-only: unknown image capability is left out. Absence doesn't prove the model is invalid or unavailable to your account. For OpenCode, the explicit `provider/model` base before `#variant` is checked. If the catalog loads successfully but omits that model, fazai may try one other listed model before any action. Catalog evidence is not a guarantee of vision support or account access.

**The capsule says a model isn't available and tries another one.** The saved model was positively verified as unusable before the turn acted, so fazai told you before substituting another model. Claude Code and Codex use the CLI default. OpenCode tries one other listed `provider/model` base, not its CLI default. If no listed model with positive image evidence remains, the turn fails with a clear error. Pick another model or clear **Model**. For Claude Code and Codex, absence from a picker catalog alone never causes this substitution.

**Effort seems to have no effect.** Codex and OpenCode apply an effort only when the live selected model advertises exactly that level. A valid setting the model doesn't advertise is ignored rather than replaced. Empty uses the CLI default.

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
| The accessibility bus isn't available | Optional. Start `at-spi2-core` so the agent can find buttons by name. fazai works from screenshots without it. |

## Browser extension

The browser extension check is optional. If it warns, browser work still continues with desktop screenshots, clicks and typing. To make page work faster and more reliable, install it with the [browser extension guide](./browser.md). If you don't use a Chromium-based browser or don't want the extension, ignore the warning.

## Common problems

**The capsule doesn't appear.** Check the daemon is running (`systemctl --user status fazai`) and that your key binding runs `fazai ctl talk`. Try it in a terminal: an error there names the problem.

**Clicks land in the wrong place.** Take a fresh screenshot by asking again; windows that moved since the last look throw clicks off. If it happens on every click under a scaled or rotated output, open an issue with your output setup (`niri msg outputs` or `swaymsg -t get_outputs`).

**The capsule doesn't take keyboard focus.** On niri, a capsule that was already open may need a click before it takes the keyboard. Esc and the buttons still work with the mouse.

**Emoji go missing when fazai types in a browser.** fazai types text the way an input method does when the focused field supports it, which carries any character. If you run an input method of your own (fcitx5, IBus), the compositor gives it that role and fazai types with key presses instead, and Chromium-based apps (Chrome, Helium, Electron) drop emoji typed as keys. Ask fazai to paste the text instead.

**Nothing happens after “Approval needed”.** The capsule is waiting for you: press Enter or **Allow**, or `fazai ctl approve`.

## Logs

```bash
journalctl --user -u fazai -f
```

For GTK and GLib detail, run with `FAZAI_DEBUG=1 G_MESSAGES_DEBUG=all` (see [Settings](./settings.md#environment)).

Still stuck? [Open an issue](https://github.com/nathabonfim59/fazai/issues) with the `fazai doctor` output and the log.
