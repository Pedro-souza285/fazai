# Browser extension

The fazai browser extension lets your selected agent (Claude Code, Codex or OpenCode) see and act in the active tab of a Chromium-based browser (Chrome, Chromium, Helium or Brave). Instead of reading a page from screenshots, it gets a tree of elements with stable refs and acts on them directly, which is faster and more reliable on long pages. This page is also published at https://nathabonfim59.github.io/fazai/browser.

Without the extension, or while it is not connected, the browser tools answer “Browser extension is not connected” and fazai works in the page with the desktop tools as usual.

## What you need

- A Chromium-based browser on Linux: Chrome, Chromium, Helium or Brave.
- fazai installed, with the `fazai` daemon available.
- The extension files, either from the installed package at `/usr/share/fazai/extension` or from `extension/` in a source checkout.

The runtime files are exactly `manifest.json`, `worker.js`, `worker-transport.js`, `commands.js`, `snapshot.js` and `content.js`. There is no build step.

## Install

### 1. Register the native host

```bash
fazai browser install
```

This writes per-user files under your config directory. It needs no root, does not edit browser profiles, and does not start a browser or the daemon. To install for one browser, pass `--browser`; the default is all of them:

```bash
fazai browser install --browser helium
```

The command prints each manifest path it wrote, including paths written before a later browser fails. Paths below use `~/.config`; when `$XDG_CONFIG_HOME` is set, that directory is used instead.

| browser | `--browser` | host manifest |
|---|---|---|
| Chrome | `chrome` | `~/.config/google-chrome/NativeMessagingHosts/com.fazai.browser.json` |
| Chromium | `chromium` | `~/.config/chromium/NativeMessagingHosts/com.fazai.browser.json` |
| Helium | `helium` | `~/.config/net.imput.helium/NativeMessagingHosts/com.fazai.browser.json` |
| Brave | `brave` | `~/.config/BraveSoftware/Brave-Browser/NativeMessagingHosts/com.fazai.browser.json` |

It also writes the wrapper `~/.config/fazai/browser-host`. The manifests point to that wrapper, which runs the resolved absolute path of the `fazai` binary with `browser-host` and forwards the browser's arguments. Re-running the command is safe: it replaces the files atomically. If you move or reinstall `fazai`, run `fazai browser install` again so the wrapper points at the new path.

Each host manifest uses the name `com.fazai.browser`, type `stdio`, the wrapper path, and the extension origin `chrome-extension://ffjknmdagadmjdipnkiijkgplmoianch/`. That ID comes from the public `key` in `manifest.json`, so an unpacked extension keeps the same ID wherever its folder is loaded from. You do not run `fazai browser-host` yourself; the browser starts it through the wrapper.

### 2. Load the extension

Load the extension folder as an unpacked extension:

- installed package: `/usr/share/fazai/extension`
- source checkout: `extension/` inside the repository

Test files (`*.test.js`) sit next to the runtime files in a checkout, are ignored by the browser and are not installed by the package.

Open the extensions page (`chrome://extensions` in Chrome, Chromium and Helium; `brave://extensions` in Brave), turn on **Developer mode**, press **Load unpacked** and choose the folder above. Select the folder itself, not a file or its parent.

If any `http` or `https` tabs were already open before the extension was loaded or reloaded, reload those tabs. The content scripts that read and act on a page are injected when the page loads, so tabs that were already open do not have them until reloaded.

### 3. Start and check the connection

Start fazai (`fazai` or `systemctl --user start fazai`) and browse normally. The extension's service worker starts the native host, which connects to the running daemon over its local socket (`$XDG_RUNTIME_DIR/fazai/fazai.sock`, or `FAZAI_SOCKET`). Neither the daemon nor the extension installer starts a browser.

The daemon reports the connection in its optional setup health: `fazai ctl status` shows it in `health.Browser` in its JSON output (and the Setup page shows the same checks). It is empty while an extension is connected and otherwise gives the reason, such as `Browser extension is not connected`. The check never starts a browser. When you ask fazai something in a web page, its prompt reflects whether the extension is connected; disconnected browser calls fail immediately without doing anything.

Only one browser profile is connected at a time: the first healthy connection wins. If another browser or profile also has the extension, it waits and retries with a capped backoff until the current one disconnects; commands and tab lists apply only to the connected profile.

## Reconnect

The extension reconnects by itself:

- If the browser is open before the daemon starts, the extension keeps retrying with a capped delay and connects once the daemon answers.
- If the daemon restarts or the connection drops mid-conversation, the tools report that the extension is not connected and fazai falls back to desktop tools for that turn. When the extension reconnects, the browser tools work again in the same conversation.
- If you reload the extension or load an updated copy, reload the open tabs too so their content scripts are fresh.
- To switch which profile is connected, close the connected browser or disable the extension there; a waiting profile connects after the old session ends.

Commands are not retried across a lost connection: a cancelled or disconnected action is never sent twice.

## Permissions and limits

The extension requests:

- `tabs` and `nativeMessaging` to list and control tabs and talk to the native host.
- `<all_urls>` host permission. Chrome only allows `captureVisibleTab` (the tab screenshot used by `browser_screenshot`) with `<all_urls>` or a user gesture's `activeTab`; fazai takes screenshots on its own, so it needs `<all_urls>`.
- Content scripts (`snapshot.js`, then `content.js`) declared for `http://*/*` and `https://*/*` only, in the top frame (`all_frames: false`) and isolated from the page's own scripts.

A tab screenshot shows whatever is visible in the active tab, just as you see it; the extension does not read password field values, cookies, site storage APIs, history or private browser internals. Browser-level tab actions (listing, activating, closing, opening and navigating normal tabs, including the new tab page) work across the browser's normal tabs. Page content operations (snapshots, text, clicks, filling, selecting, key presses, scrolling, selector waits and screenshots) run only on ordinary `http` and `https` top-frame pages; privileged and browser-internal pages (such as `chrome://`, extension pages, `view-source:` and local file URLs) are refused. There is no arbitrary script execution or network fetching, and no page-supplied code is evaluated. The native host only accepts the exact extension origin `chrome-extension://ffjknmdagadmjdipnkiijkgplmoianch/` and forwards protocol messages between the daemon and the extension.

Page limits to know:

- Only the top frame's ordinary light DOM is supported. Content inside any iframe (same-origin or cross-origin) or inside shadow DOM is not supported; use desktop tools for those.
- Keyboard actions dispatch synthetic events. Control keys are supported, and Enter and Space trigger their native behavior on applicable controls. Tab and printable-character editing defaults are not emulated: use `browser_fill` for text, and fall back to desktop input for browser shortcuts, Tab focus changes or sites that require trusted user events.
- A snapshot's refs are valid only for that snapshot of that document. After navigation or page changes, take a new snapshot; stale, detached or invisible refs are rejected rather than re-found by text or selector.
- `browser_screenshot` captures the active tab, not a monitor, and its image has no desktop coordinates. Images are passed to the model in memory and never written to disk; history stores text and step summaries only, and audio is never saved. See [Safety and privacy](./safety.md).
- Approvals, takeover pause and Esc work as for desktop actions. Changing actions such as clicking, typing, selecting, pressing keys, scrolling, navigating, opening and closing tabs carry the same consequential metadata and follow your [Approvals](./using.md#approvals) setting. `run_command` always asks except with yolo on, which skips approval prompts for every action, including `run_command`; Esc and physical takeover still apply. See [What Claude can do](./tools.md).

## Uninstall

There is no uninstall command; the installer only writes files you own.

1. Remove the extension from the browser's extensions page, or delete the unpacked folder if you no longer want it.
2. Delete the host manifests it installed and the wrapper. With the default `~/.config`:

```bash
rm -f ~/.config/google-chrome/NativeMessagingHosts/com.fazai.browser.json \
      ~/.config/chromium/NativeMessagingHosts/com.fazai.browser.json \
      ~/.config/net.imput.helium/NativeMessagingHosts/com.fazai.browser.json \
      ~/.config/BraveSoftware/Brave-Browser/NativeMessagingHosts/com.fazai.browser.json \
      ~/.config/fazai/browser-host
```

When `$XDG_CONFIG_HOME` is set, use that directory instead of `~/.config`. If you installed for one browser only, remove only its manifest. Remove only `browser-host` from `~/.config/fazai`: that folder also holds `settings.json`. Empty `NativeMessagingHosts` folders can be left or removed.
