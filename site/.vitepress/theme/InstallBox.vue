<script setup lang="ts">
/** The hero's install tabs, from the `install` frontmatter. The first tab copies an agent prompt. */
import { computed, ref } from 'vue'
import { useData } from 'vitepress'
import CopyButton from './CopyButton.vue'
import HomeLink from './HomeLink.vue'

const prompt = [
  'Install fazai for me: a voice assistant that uses my coding agent to act on my Linux desktop.',
  'Follow https://nathabonfim59.github.io/fazai/agent-install.md step by step.',
  'Ask me before anything that needs sudo, and never ask for my password.',
].join('\n')

const { frontmatter: fm } = useData()
const active = ref(0)
const tab = computed(() => fm.value.install[active.value])
const text = computed<string>(() => (tab.value.prompt ? prompt : tab.value.command))
const tabs = ref<HTMLElement[]>([])

function move(e: KeyboardEvent) {
  const n = fm.value.install.length
  const to = { ArrowRight: active.value + 1, ArrowLeft: active.value - 1, Home: 0, End: n - 1 }[e.key]
  if (to === undefined) return
  e.preventDefault()
  active.value = (to + n) % n
  tabs.value[active.value]?.focus()
}
</script>

<template>
  <div id="install" class="fz-install">
    <div class="fz-tabs" role="tablist" aria-label="Install fazai" @keydown="move">
      <button
        v-for="(t, i) in fm.install" :id="`fz-tab-${i}`" :key="t.name" ref="tabs"
        type="button" role="tab" aria-controls="fz-install-panel"
        :aria-selected="i === active" :tabindex="i === active ? 0 : -1" @click="active = i"
      >{{ t.name }}</button>
    </div>
    <div id="fz-install-panel" role="tabpanel" :aria-labelledby="`fz-tab-${active}`">
      <div class="fz-install-body">
        <HomeLink v-if="tab.download" class="fz-download" :to="tab.download" />
        <template v-else>
          <pre :class="{ 'fz-prompt': tab.prompt }" tabindex="0"><code>{{ text }}</code></pre>
          <CopyButton :key="active" :text="text" :label="tab.prompt ? 'Copy the install prompt' : 'Copy the install commands'" />
        </template>
      </div>
      <p class="fz-install-note">{{ tab.note }} <HomeLink :to="tab.link" /></p>
    </div>
  </div>
</template>
