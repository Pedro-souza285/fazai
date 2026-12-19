<script setup lang="ts">
/**
 * A replica of the HUD capsule over a small mock desktop, playing one real turn: listening,
 * transcribing, looking, clicking (with the click pulse), typing, asking before sending, done.
 * Colors, radii and the spring come from docs/design.md. It pauses off screen, in a hidden tab
 * and on the pause button; with reduced motion the capsule jumps instead of springing.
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
      <!-- The mock desktop: one chat window. -->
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
    <button type="button" class="fz-demo-pause" :aria-pressed="paused" @click="paused = !paused">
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
  max-width: 560px;
}
.fz-demo--reduced { --morph: 0ms; }

.fz-screen {
  position: relative;
  aspect-ratio: 16 / 10.5;
  border-radius: 12px;
  overflow: hidden;
  background:
    radial-gradient(120% 80% at 80% 0%, rgba(59, 108, 255, 0.16), transparent 60%),
    radial-gradient(90% 70% at 0% 100%, rgba(139, 92, 246, 0.12), transparent 60%),
    #0b0b0d;
  border: 1px solid var(--fz-hairline);
  box-shadow: 0 24px 60px -24px rgba(0, 0, 0, 0.6);
}

/* Mock app */
.fz-app {
  position: absolute;
  inset: 18% 7% 8% 7%;
  display: flex;
  border-radius: 8px;
  overflow: hidden;
  background: #161616;
  border: 1px solid #282828;
  font-size: 12px;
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
.fz-app-main { flex: 1; display: flex; flex-direction: column; justify-content: flex-end; gap: 8px; padding: 12px; }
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

/* Capsule (design.md: capsule radius 14, island 40 high, status dot 8, label 13/530) */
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

@media (max-width: 640px) {
  .fz-screen { aspect-ratio: 4 / 3.9; }
  .fz-app { inset: 24% 5% 6% 5%; }
}
@keyframes fz-wave { 0%, 100% { transform: scaleY(0.35); } 50% { transform: scaleY(1); } }
@keyframes fz-pulse { from { transform: scale(0); opacity: 1; } to { transform: scale(1); opacity: 0; } }
@keyframes fz-pulse-reduced { 0%, 73% { opacity: 1; } to { opacity: 0; } }
@keyframes fz-blink { 50% { opacity: 0; } }
@media (prefers-reduced-motion: reduce) {
  .fz-caret { animation: none; }
}
</style>
