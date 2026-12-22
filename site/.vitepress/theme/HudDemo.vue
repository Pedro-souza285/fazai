<script setup lang="ts">
/**
 * A replica of the HUD capsule over a small mock desktop, playing one real turn: listening,
 * transcribing, looking, clicking (with the click pulse), typing, asking before sending, done.
 * Colors, radii and the spring come from docs/design.md. It pauses off screen, in a hidden tab
 * and on the pause button. The steps below follow the turn, and a click jumps to one; with reduced motion the capsule jumps instead of springing.
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'

type State = 'listening' | 'transcribing' | 'thinking' | 'acting' | 'waiting' | 'done'
interface Scene {
  state: State
  label: string
  ms: number
  heard?: string
  pulse?: boolean
  typed?: boolean
  approval?: boolean
  sent?: boolean
}

interface Step { title: string; state: string; scenes: number[]; details: string }
defineProps<{ steps: Step[] }>()

const reply = 'Sure, see you at eight'
const scenes: Scene[] = [
  { state: 'listening', label: 'Listening…', ms: 2200 },
  { state: 'transcribing', label: '', heard: 'Tell Ana I’ll be there at eight', ms: 2000 },
  { state: 'thinking', label: 'Looking at the screen', ms: 1500 },
  { state: 'acting', label: 'Clicking “Reply”', pulse: true, ms: 1400 },
  { state: 'acting', label: 'Typing the reply', typed: true, ms: 1700 },
  { state: 'waiting', label: 'Send this message?', typed: true, approval: true, ms: 2300 },
  { state: 'done', label: 'Sent the reply to Ana', typed: false, sent: true, ms: 2600 },
]

const index = ref(0)
const scene = computed(() => scenes[index.value])
const paused = ref(false)
const visible = ref(true)
const pageShown = ref(true)
const reduced = ref(false)
const capsuleWidth = ref<number | null>(null)
const pulseKey = ref(0)
const typedChars = ref(0)

const root = ref<HTMLElement>()
const content = ref<HTMLElement>()
let timer: ReturnType<typeof setTimeout> | undefined
let typer: ReturnType<typeof setInterval> | undefined
let observer: IntersectionObserver | undefined
let media: MediaQueryList | undefined

const running = computed(() => !paused.value && visible.value && pageShown.value)

function schedule() {
  clearTimeout(timer)
  if (running.value) timer = setTimeout(next, scene.value.ms)
}

function next() {
  index.value = (index.value + 1) % scenes.length
}

async function measure() {
  await nextTick()
  if (content.value) capsuleWidth.value = content.value.scrollWidth
}

function typeReply() {
  clearInterval(typer)
  if (!scene.value.typed) {
    typedChars.value = 0 // sent (or not started): the field is empty
    return
  }
  if (typedChars.value >= reply.length) return
  if (reduced.value) {
    typedChars.value = reply.length
    return
  }
  typer = setInterval(() => {
    typedChars.value++
    if (typedChars.value >= reply.length) clearInterval(typer)
  }, 45)
}

watch(index, () => {
  if (index.value === 0) typedChars.value = 0
  if (scene.value.pulse) pulseKey.value++
  typeReply()
  measure()
  schedule()
})
watch(running, schedule)

function onVisibility() {
  pageShown.value = document.visibilityState === 'visible'
}
function onMotion() {
  reduced.value = !!media?.matches
}

onMounted(() => {
  media = window.matchMedia('(prefers-reduced-motion: reduce)')
  onMotion()
  media.addEventListener('change', onMotion)
  document.addEventListener('visibilitychange', onVisibility)
  window.addEventListener('resize', measure)
  observer = new IntersectionObserver(([e]) => (visible.value = e.isIntersecting), { threshold: 0.2 })
  if (root.value) observer.observe(root.value)
  measure()
  schedule()
})

onBeforeUnmount(() => {
  clearTimeout(timer)
  clearInterval(typer)
  observer?.disconnect()
  media?.removeEventListener('change', onMotion)
  document.removeEventListener('visibilitychange', onVisibility)
  window.removeEventListener('resize', measure)
})

const typed = computed(() => reply.slice(0, typedChars.value))
</script>

<template>
  <div ref="root" class="fz-demo" :class="{ 'fz-demo--reduced': reduced }">
    <div
      class="fz-screen"
      role="img"
      aria-label="The fazai capsule at the top of a desktop: it listens, reads the screen, clicks Reply, types the answer, asks before sending, then confirms it was sent."
    >
      <!-- The mock desktop: niri columns, the focused chat between two that run off screen. -->
      <div class="fz-side fz-side--left" aria-hidden="true">
        <p><b>~/notes</b> git status</p>
        <p>On branch main</p>
        <p>nothing to commit, working tree clean</p>
        <p><b>~/notes</b> <i /></p>
      </div>
      <div class="fz-side fz-side--right" aria-hidden="true">
        <strong>Today</strong>
        <p><b>14:00</b> Design review</p>
        <p><b>18:00</b> Gym</p>
        <p class="fz-event"><b>20:00</b> Dinner</p>
      </div>
      <div class="fz-app" aria-hidden="true">
        <div class="fz-app-side">
          <div class="fz-chat fz-chat--on"><i class="fz-avatar" />Ana</div>
          <div class="fz-chat"><i class="fz-avatar fz-avatar--b" />Team</div>
          <div class="fz-chat"><i class="fz-avatar fz-avatar--c" />Bruno</div>
        </div>
        <div class="fz-app-main">
          <div class="fz-msg">Dinner tonight?</div>
          <div class="fz-msg fz-msg--me" :class="{ 'fz-msg--in': scene.sent }">{{ reply }}</div>
          <div class="fz-compose">
            <span class="fz-field">{{ typed }}<b v-if="scene.typed && !scene.approval" class="fz-caret" /></span>
            <span class="fz-reply">Reply</span>
            <span v-if="scene.pulse" :key="pulseKey" class="fz-pulse" />
          </div>
        </div>
      </div>

      <!-- The capsule. -->
      <div class="fz-capsule-wrap" aria-hidden="true">
        <div
          class="fz-capsule"
          :class="[`fz-${scene.state}`, { 'fz-capsule--tall': scene.approval }]"
          :style="capsuleWidth ? { width: `${capsuleWidth}px` } : undefined"
        >
          <div ref="content" class="fz-capsule-content">
            <div class="fz-row">
              <span class="fz-dot" />
              <span v-if="scene.state === 'listening'" class="fz-wave"><i /><i /><i /><i /><i /></span>
              <span v-if="scene.heard" class="fz-label fz-heard">{{ scene.heard }}</span>
              <span v-else class="fz-label">{{ scene.label }}</span>
            </div>
            <div v-if="scene.approval" class="fz-approval">
              <span class="fz-approval-detail">“{{ reply }}” to Ana</span>
              <span class="fz-actions"><span class="fz-btn">Deny</span><span class="fz-btn fz-btn--primary">Allow</span></span>
            </div>
          </div>
        </div>
      </div>
    </div>
    <ol class="fz-steps">
      <li v-for="s in steps" :key="s.title">
        <button type="button" :aria-current="s.scenes.includes(index) ? 'step' : undefined" @click="index = s.scenes[0]">
          <span class="fz-step-title"><i :class="`fz-state-${s.state}`" />{{ s.title }}</span>
          <span class="fz-step-text">{{ s.details }}</span>
        </button>
      </li>
    </ol>
    <button type="button" class="fz-demo-pause" @click="paused = !paused">
      {{ paused ? 'Play the demo' : 'Pause the demo' }}
    </button>
  </div>
</template>

<style scoped>
.fz-demo {
  --spring: cubic-bezier(0.34, 1.28, 0.64, 1);
  --morph: 300ms;
  position: relative;
  width: 100%;
}
.fz-demo--reduced { --morph: 0ms; }

.fz-screen {
  position: relative;
  height: clamp(400px, 38vw, 500px);
  border-radius: 12px;
  overflow: hidden;
  background:
    radial-gradient(90% 110% at 50% 115%, #3b6cff, transparent 70%),
    linear-gradient(#0a1230, #12246b);
  border: 1px solid var(--fz-hairline);
}

/* Mock app */
.fz-app {
  position: absolute;
  inset: 84px 22% 28px;
  display: flex;
  border-radius: 8px;
  overflow: hidden;
  background: #161616;
  outline: 2px solid #7f9dff;
  font-size: 15px;
  color: #d9d9de;
}
.fz-app-side {
  width: 30%;
  padding: 10px 8px;
  background: #101010;
  border-right: 1px solid #222;
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.fz-chat { display: flex; align-items: center; gap: 8px; padding: 6px; border-radius: 6px; color: #aeaeae; }
.fz-chat--on { background: #212121; color: #fafafa; }
.fz-avatar { width: 16px; height: 16px; border-radius: 50%; background: #e07a5f; flex: none; }
.fz-avatar--b { background: #3d8b7d; }
.fz-avatar--c { background: #8f7ad6; }
.fz-app-main { flex: 1; min-width: 0; display: flex; flex-direction: column; justify-content: flex-end; gap: 8px; padding: 12px; }
.fz-msg { align-self: flex-start; max-width: 75%; padding: 6px 10px; border-radius: 10px; background: #242424; }
.fz-msg--me {
  align-self: flex-end;
  background: #2b4bc4;
  color: #fff;
  opacity: 0;
  transform: translateY(6px);
  transition: opacity 200ms, transform var(--morph) var(--spring);
}
.fz-msg--in { opacity: 1; transform: none; }
.fz-compose { position: relative; display: flex; gap: 8px; align-items: center; }
.fz-field {
  flex: 1;
  min-width: 0;
  height: 28px;
  padding: 0 10px;
  line-height: 26px;
  border-radius: 6px;
  background: #0f0f0f;
  border: 1px solid #2a2a2a;
  white-space: nowrap;
  overflow: hidden;
}
.fz-caret { display: inline-block; width: 1px; height: 12px; margin-left: 1px; background: #fafafa; vertical-align: -2px; animation: fz-blink 1s steps(1) infinite; }
.fz-reply { padding: 6px 12px; border-radius: 6px; background: #242424; color: #fafafa; font-weight: 530; }
.fz-pulse {
  position: absolute;
  right: 22px;
  top: 50%;
  width: 56px;
  height: 56px;
  margin: -28px -28px 0 0;
  border-radius: 50%;
  border: 2px solid #8b5cf6;
  animation: fz-pulse 450ms ease-out 1 both;
  pointer-events: none;
}
.fz-demo--reduced .fz-pulse { animation: fz-pulse-reduced 600ms linear 1 both; }

/* Neighbouring columns */
.fz-side {
  position: absolute;
  top: 84px;
  bottom: 28px;
  width: 26%;
  padding: 18px 20px;
  border-radius: 8px;
  background: #111114;
  color: #aeaeae;
  font-size: 14px;
  line-height: 1.5;
}
.fz-side p { margin: 0 0 8px; }
.fz-side--left { right: calc(78% + 16px); font-family: var(--fz-mono); font-size: 13px; padding-left: calc(4% + 64px); }
.fz-side--left b { color: #6b8fff; font-weight: 500; }
.fz-side--left i { display: inline-block; width: 8px; height: 15px; background: #aeaeae; vertical-align: -3px; }
.fz-side--right { left: calc(78% + 16px); }
.fz-side--right strong { display: block; margin-bottom: 14px; color: #fafafa; font-size: 16px; }
.fz-side--right b { margin-right: 6px; font-weight: 500; font-variant-numeric: tabular-nums; }
.fz-side--right .fz-event { color: #fafafa; }

/* Steps of the turn */
.fz-steps { display: grid; grid-template-columns: repeat(5, minmax(0, 1fr)); gap: 8px; margin: 12px 0 0; padding: 0; list-style: none; }
.fz-steps button { display: block; width: 100%; height: 100%; padding: 14px 16px 16px; border-radius: 8px; text-align: left; vertical-align: top; }
.fz-steps button:hover { background: var(--fz-panel); }
.fz-steps button[aria-current] { background: var(--fz-raised); }
.fz-step-title { display: flex; align-items: center; gap: 10px; font-size: 16px; font-weight: 600; color: var(--vp-c-text-1); }
.fz-step-title i { width: 8px; height: 8px; border-radius: 50%; flex: none; }
.fz-step-text { display: block; margin-top: 6px; font-size: 14px; line-height: 1.5; color: var(--vp-c-text-2); }

/* Capsule, drawn at 1.2x on wide screens (design.md: capsule radius 14, island 40 high, status dot 8, label 13/530) */
.fz-capsule-wrap { position: absolute; top: 12px; left: 0; right: 0; display: flex; justify-content: center; }
.fz-capsule {
  overflow: hidden;
  border-radius: 14px;
  background: rgba(14, 14, 16, 0.94);
  border: 1px solid rgba(255, 255, 255, 0.08);
  box-shadow: 0 10px 30px -10px rgba(0, 0, 0, 0.7);
  color: rgb(235, 235, 240);
  transition: width var(--morph) var(--spring);
}
.fz-capsule-content { display: inline-flex; flex-direction: column; padding: 0 14px; white-space: nowrap; }
.fz-row { display: flex; align-items: center; gap: 10px; height: 40px; }
.fz-dot { width: 8px; height: 8px; border-radius: 50%; background: var(--dot); box-shadow: 0 0 12px var(--glow); flex: none; transition: background 160ms; }
.fz-label { font-size: 13px; font-weight: 530; letter-spacing: -0.005em; }
.fz-heard { color: rgb(235, 235, 240); }
.fz-heard::after { content: '…'; color: #aeaeae; }

.fz-listening { --dot: rgb(255, 6, 9); --glow: rgba(255, 6, 9, 0.7); }
.fz-transcribing, .fz-thinking { --dot: #3b6cff; --glow: rgba(10, 46, 173, 0.9); }
.fz-acting { --dot: #8b5cf6; --glow: rgba(139, 92, 246, 0.7); }
.fz-waiting { --dot: #f5a524; --glow: rgba(245, 165, 36, 0.6); }
.fz-done { --dot: rgb(48, 209, 88); --glow: rgba(48, 209, 88, 0.6); }

.fz-wave { display: inline-flex; align-items: center; gap: 2px; height: 14px; }
.fz-wave i { width: 2px; height: 100%; border-radius: 1px; background: rgb(255, 6, 9); animation: fz-wave 900ms ease-in-out infinite; }
.fz-wave i:nth-child(2) { animation-delay: -150ms; }
.fz-wave i:nth-child(3) { animation-delay: -300ms; }
.fz-wave i:nth-child(4) { animation-delay: -450ms; }
.fz-wave i:nth-child(5) { animation-delay: -600ms; }
.fz-demo--reduced .fz-wave i { animation: none; height: 60%; }

.fz-approval { display: flex; flex-direction: column; gap: 10px; padding: 0 0 12px 18px; }
.fz-approval-detail {
  padding: 6px 10px;
  border-radius: 8px;
  background: #242424;
  font-size: 12px;
  color: #fafafa;
}
.fz-actions { display: flex; justify-content: flex-end; gap: 6px; }
.fz-btn { padding: 4px 12px; border-radius: 6px; background: #242424; font-size: 12px; font-weight: 530; }
.fz-btn--primary { background: #fafafa; color: #111; }

.fz-demo-pause {
  margin-top: 10px;
  padding: 4px 0;
  font-size: 12px;
  color: var(--vp-c-text-2);
  text-decoration: underline;
  text-decoration-color: var(--vp-c-divider);
  text-underline-offset: 3px;
}
.fz-demo-pause:hover { color: var(--vp-c-text-1); }

@media (min-width: 961px) {
  .fz-app-side { padding: 14px 12px; }
  .fz-app-main { padding: 18px; gap: 12px; }
  .fz-msg { padding: 9px 14px; }
  .fz-field { height: 38px; line-height: 36px; }
  .fz-reply { padding: 8px 16px; }
  .fz-capsule-wrap { top: 14px; }
  .fz-capsule { border-radius: 17px; }
  .fz-capsule-content { padding: 0 18px; }
  .fz-row { height: 48px; gap: 12px; }
  .fz-label { font-size: 16px; }
  .fz-approval-detail, .fz-btn { font-size: 14px; }
}
@media (max-width: 960px) {
  .fz-side { display: none; }
  .fz-app { inset: 72px 6% 24px; font-size: 13px; }
  .fz-steps { grid-template-columns: 1fr; gap: 2px; }
  .fz-steps button { display: grid; grid-template-columns: 110px minmax(0, 1fr); gap: 12px; padding: 10px 12px; }
  .fz-step-text { margin-top: 0; }
}
@media (max-width: 640px) {
  .fz-screen { height: 340px; }
  .fz-app { inset: 72px 4% 16px; }
}
@keyframes fz-wave { 0%, 100% { transform: scaleY(0.35); } 50% { transform: scaleY(1); } }
@keyframes fz-pulse { from { transform: scale(0); opacity: 1; } to { transform: scale(1); opacity: 0; } }
@keyframes fz-pulse-reduced { 0%, 73% { opacity: 1; } to { opacity: 0; } }
@keyframes fz-blink { 50% { opacity: 0; } }
@media (prefers-reduced-motion: reduce) {
  .fz-caret { animation: none; }
}
</style>
