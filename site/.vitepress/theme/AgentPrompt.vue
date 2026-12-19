<script setup lang="ts">
/** Hero action: copies a ready-made install prompt for a coding agent. */
import { ref } from 'vue'
import { withBase } from 'vitepress'

const prompt = [
  'Install fazai for me: a voice assistant that uses my Claude Code subscription to act on my Linux desktop.',
  'Follow https://nathabonfim59.github.io/fazai/agent-install.md step by step.',
  'Ask me before anything that needs sudo, and never ask for my password.',
].join('\n')

const copied = ref(false)
let timer: ReturnType<typeof setTimeout> | undefined

async function copy() {
  try {
    await navigator.clipboard.writeText(prompt)
  } catch {
    window.location.href = withBase('/agent-install')
    return
  }
  copied.value = true
  clearTimeout(timer)
  timer = setTimeout(() => (copied.value = false), 2000)
}
</script>

<template>
  <div class="fz-agent">
    <button type="button" class="fz-agent-btn" :title="prompt" @click="copy">
      <span aria-hidden="true">&gt;_</span>
      {{ copied ? 'Copied: paste it into your agent' : 'Copy an install prompt for your agent' }}
    </button>
    <a class="fz-agent-link" :href="withBase('/agent-install')">What it does</a>
    <span class="sr-only" aria-live="polite">{{ copied ? 'Prompt copied' : '' }}</span>
  </div>
</template>
