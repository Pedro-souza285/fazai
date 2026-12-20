# Settings

Change settings on the Settings page of the fazai window (`fazai ctl show window`). Edits are a draft until you press **Save**; then they apply at once, including the capsule's position. **Discard changes** goes back to what was saved.

## What you can set

| setting | default | what it does |
|---|---|---|
| **Model** | Claude Code's default | A Claude Code model name, like `claude-sonnet-4-5`. Empty uses whatever `claude` uses by default. |
| **Effort** | Default | How long Claude thinks before acting: Low, Medium, High, X-high or Max. |
| **Ask before** | Important steps | When to stop for your OK. See [Approvals](./using.md#approvals). Commands always ask, unless yolo is on (`fazai ctl yolo on`). |
| **Require takeover detection** | on | Act only while fazai can tell when you touch the mouse or keyboard. Turn off only if you can't join the `input` group. |
| **Language hint** | Hex's setting | Passed to Hex for dictation, like `pt-BR`. |
| **Follow-up window** | 3m | Requests within this time continue the same conversation. Write it like `3m` or `90s`; `0s` makes every request a new conversation. |
| **Show markers and annotations** | on | The ring before each click, and the circles, arrows and labels Claude draws to point things out. |
| **HUD position** | Top | The edge of the screen the capsule appears on. |

## Where things are kept

| what | where |
|---|---|
| settings | `~/.config/fazai/settings.json` (or `$XDG_CONFIG_HOME/fazai`) |
| conversation history | `~/.local/state/fazai/history/` (or `$XDG_STATE_HOME/fazai`), one JSON file per conversation |
| daemon socket | `$XDG_RUNTIME_DIR/fazai/fazai.sock` |

History holds your requests, Claude's answers and a one-line summary of each step. It never holds screenshots or audio. Delete conversations from the Conversations page, or remove the folder.

`settings.json` is written by the window; you rarely need to edit it. If you do, stop the daemon first. Fields you leave out keep their defaults, and if fazai can't read the file it reports the problem and runs with the defaults. The field names are `agent` (`claude`, `codex` or `opencode`; empty means `claude`), `model`, `effort`, `approvals` (`consequential`, `everything`, `nothing` or `yolo`), `need_takeover`, `language`, `continue_within` (in nanoseconds), `show_overlay` and `hud_edge` (`top` or `bottom`).

## Environment

| variable | effect |
|---|---|
| `FAZAI_SOCKET` | Use another socket path for the daemon and `fazai ctl`. Handy for a second, test instance. |
| `FAZAI_DEBUG=1` | Let GTK and GLib messages below warning level through to the log. |
| `G_MESSAGES_DEBUG=all` | Also needed for debug lines from GLib's named domains. |

For the systemd unit, add them with `systemctl --user edit fazai`:

```ini
[Service]
Environment=FAZAI_DEBUG=1
Environment=G_MESSAGES_DEBUG=all
```

and read the log with `journalctl --user -u fazai -f`.
