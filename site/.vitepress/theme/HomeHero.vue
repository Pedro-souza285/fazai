<script setup lang="ts">
/**
 * Replaces VitePress's VPHomeHero (aliased in config.mts). Reads the same `hero` frontmatter, plus
 * `hero.command` (the first thing to run, with a copy button). The capsule demo sits beside it.
 */
import { ref } from 'vue'
import { useData, withBase } from 'vitepress'
import AgentPrompt from './AgentPrompt.vue'
import HudDemo from './HudDemo.vue'

const { frontmatter: fm } = useData()
const href = (link: string) => (/^[a-z]+:/i.test(link) ? link : withBase(link))

const copied = ref(false)
let timer: ReturnType<typeof setTimeout> | undefined
async function copy() {
  try {
    await navigator.clipboard.writeText(fm.value.hero.command)
  } catch {
    return // no clipboard: the command stays selectable
  }
  copied.value = true
  clearTimeout(timer)
  timer = setTimeout(() => (copied.value = false), 2000)
}
</script>

<template>
  <section v-if="fm.hero" class="fz-hero">
    <div class="fz-hero-copy">
      <p v-if="fm.hero.name" class="fz-hero-name">{{ fm.hero.name }}<span v-if="fm.hero.gloss" class="fz-hero-gloss">{{ fm.hero.gloss }}</span></p>
      <h1 class="fz-hero-title">{{ fm.hero.text }}</h1>
      <p v-if="fm.hero.tagline" class="fz-hero-tagline">{{ fm.hero.tagline }}</p>
      <div class="fz-hero-actions">
        <a
          v-for="a in fm.hero.actions" :key="a.link"
          class="fz-button" :class="{ 'fz-button--primary': a.theme === 'brand' }" :href="href(a.link)"
        >{{ a.text }}</a>
      </div>
      <div v-if="fm.hero.command" class="fz-command">
        <code><span class="fz-command-prompt" aria-hidden="true">$ </span>{{ fm.hero.command }}</code>
        <button type="button" class="fz-command-copy" @click="copy">
          {{ copied ? 'Copied' : 'Copy' }}
          <span class="sr-only" aria-live="polite">{{ copied ? 'Command copied' : '' }}</span>
        </button>
      </div>
      <AgentPrompt />
    </div>
    <div class="fz-hero-demo">
      <HudDemo />
    </div>
  </section>
</template>
