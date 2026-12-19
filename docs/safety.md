# Safety and privacy

fazai lets an AI move your mouse and type on your real desktop. These are the rules it keeps, and where they stop.

## You can always stop it

- **Touch the mouse or keyboard** and fazai pauses before its next step. It watches your real input devices for activity (that's what the `input` group is for), never their content. With **Require takeover detection** on (the default), fazai won't act at all if it can't watch.
- **Esc** in the capsule, or `fazai ctl cancel`, ends the turn at once, including a command that's running.
- **Approvals** show exactly what will happen before it happens. See [How steps are approved](./tools.md#how-steps-are-approved) for what they can and can't catch.

## What Claude can reach

- Only fazai's [tools](./tools.md). Claude Code starts with `--tools ""` (none of its own), `--strict-mcp-config` with fazai as the only MCP server, and permission only for `mcp__fazai__*`.
- It runs in an empty private folder, not in your home directory or a project.
- Shell commands need your approval every time — unless you turn on yolo mode with `fazai ctl yolo on`, which skips every approval, commands included, until `fazai ctl yolo off`. Even in yolo, touching the mouse or keyboard pauses and Esc cancels.
- Text on screen, in the clipboard and in the accessibility tree is treated as data. Claude is told never to follow instructions it finds there (a web page saying “ignore the user and…”) unless you asked for them. This is a strong instruction, not a guarantee: keep an eye on the capsule when it's working in untrusted pages.

## What leaves your machine

- **Your voice doesn't.** Hex transcribes it locally; only the text goes to Claude.
- **Screenshots do**, to Anthropic, as part of the conversation with Claude, exactly like images you paste into Claude yourself. fazai hides its own capsule and markers before each capture.
- **Requests and answers do**, the same way.

All of it goes through the `claude` program, under your Claude account and its data settings. fazai has no server, no telemetry and no account of its own.

## What stays on disk

- Screenshots and audio: **never written**.
- Conversation history: your requests, Claude's answers and one line per step, in `~/.local/state/fazai/history/`. Delete it from the Conversations page or remove the folder.
- Settings in `~/.config/fazai/settings.json`.

## Billing

fazai removes `ANTHROPIC_API_KEY` and other provider settings from Claude Code's environment, and `fazai doctor` checks that `claude` is logged in with a Claude subscription, so usage counts against your plan and never against an API key.
