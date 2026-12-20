---
layout: home
title: fazai
hero:
  name: fazai
  gloss: faz aí, “go on, do it”
  text: Say what you want. fazai does it on your desktop.
  tagline: Press a key and speak. Claude Code, on your own Claude subscription by default, looks at the screen and clicks, types and scrolls for you, one step at a time in a small capsule at the top. Codex and OpenCode can be selected instead. Touch your mouse and it stops.
  actions:
    - theme: brand
      text: Get started
      link: /get-started
    - theme: alt
      text: What the agent can do
      link: /tools
  command: fazai doctor
features:
  - title: Speak, or type
    state: listening
    details: Hex transcribes your voice on your machine. Press the key again and the request goes to the selected agent. Prefer typing? Open the capsule's text field.
  - title: It sees what you see
    state: thinking
    details: The agent reads the screen through screenshots and, where apps expose it, the accessibility tree, so it can find a button by its name.
  - title: Real clicks and keys
    state: acting
    details: Wayland virtual pointer and keyboard, with a ring on screen a moment before every click. Built for niri; sway and other wlroots compositors work too.
  - title: Asks before it matters
    state: waiting
    details: Sending, deleting, buying and shell commands wait for your OK in the capsule, with the exact text shown. You choose how often it asks.
  - title: You stay in charge
    state: paused
    details: Touch the mouse or keyboard and it pauses at once. Esc cancels. No screenshots or audio are ever written to disk.
  - title: Your own login
    state: done
    details: Claude Code uses your Claude subscription by default. Codex uses a ChatGPT file login, and OpenCode uses a provider account stored in its CLI — never a provider key taken from fazai's environment.
---
