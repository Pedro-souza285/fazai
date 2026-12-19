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
- **Overlay canvas** (layer-shell, overlay layer, one per output, anchored to all edges,
  exclusive zone -1, empty input region = click-through, no keyboard). Draws click pulses and
  annotations. Hidden completely during screenshots.
- **Main window**. The main window is a normal toplevel with a 200 px sidebar and a content
  panel. See Main window below.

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
- **Settings.** Controls edit a draft. Nothing is sent until Save or Enter in a field, and
  Save and Discard are enabled only while the draft differs from the saved settings. A save is
  validated first. On success the header says "Applied" until the next edit or reopen, and the
  HUD edge and overlay follow at once. Applied means in effect, since the disk write comes later
  and a failed one arrives as a notice. A refused save keeps every draft and shows its error.
  Reopening the page keeps edited fields and takes the rest from the current settings. Fields
  the page does not edit are saved unchanged.
- **Setup.** Six checks in the order `fazai doctor` prints them, and only accessibility is
  optional. The page shows the backend's text as written, and Check again asks the controller
  to run them again. It never probes or runs anything itself. The niri shortcuts have a Copy
  button and mirror `packaging/niri-binds.kdl`, which is where the bindings are defined. The
  start-at-login command is selectable text and is never run.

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
raised fill), `button` (+`.fazai-primary` for the one primary action), `entry.fazai-entry`.
Focus is a 2 px `@fazai_focus` ring on interactive children only.

## Copy

Sentence case, plain words, present tense for steps ("Clicking “Send”", "Looking at the screen"),
no exclamation marks, "…" as one character.
