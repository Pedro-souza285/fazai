# fazai design system

fazai should feel like Hex (anomalyco/hex): a small, dark, calm capsule that appears instantly,
morphs smoothly between states, and never gets in the way. These tokens come from Hex's design
system and goldens (MIT); part B owns this file and may refine it.

## Surfaces

- **HUD capsule** (layer-shell, overlay layer, top-center of the focused output, exclusive zone
  -1, exactly 12 px from the output edge, bottom option 24 px). A bar on that edge sits under the
  capsule. Always dark, whatever the theme. Never takes keyboard focus unless the user opens the
  text field or an approval is pending (then on-demand). The capsule maps again whenever a canvas
  maps after it, so it stays above the overlay canvas, and every canvas keeps the capsule and an
  8 px margin around it free of dim, shapes and pulses. The capsule adjusts its width and height
  limits when the output resizes.
- **Yolo marker**. While Yolo is on, the capsule carries the quiet text "Yolo mode" in every
  state. Whenever the HUD would otherwise hide, a compact idle island remains for the marker.
  Screenshots still hide it.
- **Overlay canvas** (layer-shell, overlay layer, one per output, anchored to all edges,
  exclusive zone -1, empty input region = click-through, no keyboard). Draws click pulses and
  annotations.
- **Main window**. The main window is a normal toplevel with a 200 px sidebar and a content
  panel. See Main window below.
- **Pointer pass-through**. Before a tool click, move, drag or scroll is sent, the HUD capsule
  and main window ignore pointer input. The overlay canvas already does. The surfaces stay
  visible. Any already-mapped GTK popups are dismissed once at the start, and the action waits
  for their unmap. Normal hit testing returns after the last simultaneous pass ends.
- **Screenshot hiding**. Every fazai surface unmaps before a screenshot is taken.

## Color

| role | dark | light |
|---|---|---|
| window / sidebar background | `#080808` | `#fafafa` |
| content panel | `#161616` | `#ffffff` |
| sidebar item selected | `#212121` | `#e6e6e6` |
| list row selected | `#2e2e2e` | `#ebebeb` |
| secondary button fill | `#242424` | `#f0f0f0` |
| hairline | `#282828` | `#dbdbdb` |
| text | `#fafafa` | `#111111` |
| muted text | `#aeaeae` | `#6b6b6b` |

State accents (HUD dot / glow, from Hex's shader). Each accent exists in three roles:
`Glow` for the decorative dot field (no contrast requirement), `Dot` for status dots, icons
and rings (≥ 3:1 against the surface it adjoins), and `Text` for colored words on the plate
(≥ 4.5:1).

| state | glow / dot / text |
|---|---|
| listening | `rgb(255,6,9)` all three |
| transcribing / thinking | glow `rgb(10,46,173)`; dot + text `#3b6cff` |
| acting | violet `#8b5cf6` all three |
| waiting (approval) | amber `#f5a524` all three |
| done | green `rgb(48,209,88)` all three |
| error | red `rgb(255,69,58)` all three |
| paused | muted `#aeaeae` all three |
| HUD label | `rgb(235,235,240)` |

Approved accessible foreground adjustments: the deep blue `rgb(10,46,173)` stays as glow
only; the status dot and state-colored words use the lifted `#3b6cff`. State-colored words
sit on the plate, not on row fills. Targets — normal text ≥ 4.5:1 against its fill, dots,
icons and rings ≥ 3:1 against adjoining surfaces — are verified on captures, not here.

## Type

Inter (variable) for UI, system monospace for commands. Tabular numbers for anything that changes
in place (timers, counts).

| token | size / weight / line |
|---|---|
| headline | 22 / 600 / 28, tracking -0.3 |
| display | 18 / 600 / 24 |
| body | 14 / 400 / 21 |
| title | 14 / 500 |
| strong, buttons | 13 / 530 / 20 |
| row title | 13 / 440 / 20 |
| description | 12 / 400 / 18 |
| meta | 11 / 440 / 12 |

## Space and shape

- 4 pt base; steps 2, 4, 8, 12, 16, 24, 32, 48. Gutter 32, row inset 16, section gap 24, label
  gap 8, header 56, row 44 (60 with description), nav item 32.
- Radii: xs 2, sm 4, md 6 (buttons, fields), lg 8 (cards, panels), xl 10 (modals).
  Capsule 14 with concentric insides (chip 10, row 8, button 6).
- Capsule grammar: island 40 high, banner 44, expanded panel ~360–420 wide, header 36, rows 44,
  close box 28, status dot 8.

## Main window

Open it with `fazai ctl show window`.

- **Appearance.** The window follows the desktop and the HUD never does. An explicit dark or
  light color scheme wins. Without one, a dark preference or a theme name ending in "-dark"
  or ":dark" means dark, and anything else means light. Each setting is read and watched only
  where this GTK provides it. Both stylesheets are parsed when the window is built, so a change
  while it is open swaps them without an unstyled frame.
- **Showing.** The window is built on the first show and reused. A page is built the first time
  it is shown. Conversations comes first, and later shows return to the page last shown. Opening
  from hidden puts keyboard focus on the current page's sidebar button.
- **Size.** It maps at 960 × 650 px, or at the size it last had, capped per axis by the smallest
  monitor less 48 px. The size is fixed for the first two frames so tiling compositors float it,
  then released so the user can resize.
- **Closing.** Closing hides the window and keeps it built. The daemon keeps running.
- **Capture.** The window takes part in capture hiding like the HUD. It unmaps for a capture and
  is mapped again after it, without a raise. Which window has focus then is up to the
  compositor. A window closed during a capture stays closed, and a show during a capture waits
  for it to end.
- **Layout.** The sidebar holds the brand row, which is also the drag handle, and the page
  buttons (32 px, selected on press). The panel stays 8 px clear of the window edge on its free
  sides and clips its pages to its corners. Each page has its own 56 px header, 32 px gutters
  and scrolling, and navigation is instant. Conversations shows the list beside the transcript
  from a page width of about 600 px and one pane at a time below that. Delete asks for one
  confirmation.
- **Settings.** Controls edit a draft. The draft is saved only by Save or by Enter in the
  language or follow-up field. Save and Discard changes are enabled only while it differs from
  the saved settings. Before writing, untouched fields follow the current settings and deliberate
  edits win. A save is validated first. On success the header says "Applied" until the next edit
  or reopen, and the HUD edge and overlay follow at once. Applied means in effect, since the
  disk write comes later and a failed one arrives as a notice. A refused save keeps every draft
  and shows its error. Reopening the page keeps edited fields and takes the rest from the current
  settings. Fields the page does not edit are saved unchanged.
- **Agent and model.** "Conversation agent" offers Claude Code, Codex and OpenCode. An empty
  saved agent means Claude Code. Agent and model stay paired. Switching agents clears the draft
  model and model search. Choosing the same agent does not. The setup line describes only the
  saved agent. A returned model list does not mean that agent's login check passed. The inline
  picker asks for vision models on demand. It pages them eight at a time and caps the list at
  six plain row heights. "Default model" is separate from every returned ID. Rows show names
  and exact IDs. The picker shows loading, failure with Retry, no models and no matches.
  "Search models" only filters the cached list. It never edits the draft or enables Save. A
  selection missing from the list or hidden by search stays selected. Effort is visible only
  for Claude Code and Codex. Up and Down move between the default row and the filtered models,
  crossing page edges. Home and End jump to the first and last match. Page Up and Page Down
  turn pages and keep the row position where possible. Enter and Space keep GTK's normal
  activation. Hiding effort moves focus to the agent choice. Focus on Save, Discard changes
  or Dismiss moves on when they become unavailable. When activating a paging button disables
  it, focus moves to the first model row.
- **Approvals.** The choices are "Important steps", "Every change", "Commands only" and "Yolo".
  Commands only still asks before shell commands. Yolo asks for nothing and warns that even
  shell commands run without asking. "Require takeover detection" means fazai acts only while
  it can tell when the user touches the mouse or keyboard. Physical takeover pauses a turn.
  With keyboard focus in the HUD, Enter submits a non-blank open entry or allows a live
  approval. Esc dismisses an open entry. Without an open entry, it denies a live approval,
  cancels a busy turn, or closes the resting HUD. Key repeats do nothing. Closing the resting
  HUD leaves the Yolo idle marker while Yolo is on.
- **Setup.** Seven checks in fixed order. The first six match `fazai doctor`. They are the saved
  agent, Hex, takeover detection, virtual input, screen capture and accessibility. Browser
  extension follows. Accessibility and browser extension are optional and never count in the
  problem summary. The first row uses the saved agent's name. When the saved agent changes, that
  row is unchecked until the next report. The page shows the backend's text as written, and Check
  again asks the controller to run them again. It never probes or runs anything itself. Detail
  text is selectable and keyboard-focusable while shown. If hiding a detail or the browser link
  removes the focused control, focus moves to Check again. A disconnected browser extension shows
  "Install the browser extension", a keyboard-focusable link to
  [the extension page](https://nathabonfim59.github.io/fazai/browser). The niri shortcuts have
  a Copy button and mirror `packaging/niri-binds.kdl`, which is where the bindings are defined.
  The start-at-login command is selectable text and is never run.

## System tray

The tray is a StatusNotifierItem on the session bus. It registers with
`org.kde.StatusNotifierWatcher` at `/StatusNotifierWatcher`. Without a session bus or watcher,
no tray icon appears and fazai continues without a warning. While the bus stays available,
registration is tried again when a watcher appears or restarts. Primary activation is the Open
fazai action.

- **Icon.** A dark rounded square carries the state mark. Idle uses the capsule mark, listening
  a microphone, transcribing a waveform, thinking dots, acting a bolt, waiting an attention
  triangle, paused two bars, done a check and error a cross. Yolo adds a small triangle. Waiting,
  paused and error report NeedsAttention. The other states report Active.
- **Menu.** The flat order is "Talk", "Type a request", "New conversation", "Open fazai",
  "Yolo mode", "Pause" or "Resume", and "Quit". Type a request is enabled only in idle, done
  and error. Talk is enabled in those states and while listening, where it becomes "Stop
  listening". New conversation, Open fazai, Yolo mode and Quit are always enabled. Pause is
  enabled only while thinking, acting or paused, and paused changes it to Resume. Yolo mode is
  checked while on. Turning it off returns approvals to "Important steps". Disabled entries do
  nothing.

## Motion

- Morphs (size, scale): spring, 0.30 s, bounce 0.15. Opacity: same duration, no bounce.
- With reduced motion, fades take 0.16 s. It follows the desktop's animation setting live, for
  the HUD and the overlay together, and applies from the first frame.
  - The HUD jumps to its target size without a spring. The dot field’s braid stops and the
    working glint holds still. The exit fade and the state tint take 0.16 s.
  - A click pulse started in reduced mode stays at full radius, holds full opacity and fades
    over its last 0.16 s. The lead before the click is unchanged.
  - Switching on while visible ends a morph at its target. A running fade finishes from where
    it is within 0.16 s and is never lengthened. A tint already in flight keeps its duration.
    Rings on screen stop growing and keep their own fade.
  - Switching off moves nothing. The next morph springs and new pulses grow again.
- Exit fade 120 ms. "Done" confirmation 100 ms minimum; failure shown ≥ 600 ms.
- Hover is instant (no fade). Selection on press.
- Click pulse: ring expands 0 → 28 px radius and fades over ~450 ms, starting ~300 ms before the
  click is sent.

## HUD stylesheet

`internal/ui/style` is the single source for every value on this page. `fazai-hud.css` there
holds the authored rules with `fz_*` placeholders for metrics; `style.HUDCSS()` substitutes
them and prepends the generated `fazai_*` `@define-color`s. Every rule is scoped under the
`.fazai-hud` root class so the provider can load application-wide without leaking into the
window. The capsule is always dark: no media queries, all fills from the dark palette.

Classes on the root: `.fazai-hud` plus at most one state class — `.fazai-listening`,
`.fazai-transcribing`, `.fazai-thinking`, `.fazai-acting`, `.fazai-waiting`, `.fazai-paused`,
`.fazai-done`, `.fazai-error` (idle carries none). The state class recolors `.fazai-status-dot`
(component contrast) and `.fazai-state-label` (text contrast on the plate).

Element classes: `.fazai-label`, `.fazai-tentative` (unstable words, still ≥ 4.5:1),
`.fazai-meta`, `.fazai-tabular` (numbers that change in place), `.fazai-command`,
`.fazai-approval-title`, `.fazai-approval-risk`, `.fazai-approval-detail` (exact text on a
raised fill, with hidden characters shown as U+FFFD), `button` (+`.fazai-primary` for the one
primary action), `entry.fazai-entry`.
Focus is a 2 px `@fazai_focus` ring on interactive children only.

## Copy

Sentence case, plain words, present tense for steps ("Clicking “Send”", "Looking at the screen"),
no exclamation marks, "…" as one character.
