<script setup lang="ts">
import { useCopy } from './useCopy'

defineProps<{ text: string; label?: string }>()
const { copied, copy } = useCopy()
</script>

<template>
  <button type="button" class="fz-copy" :aria-label="copied ? undefined : label" @click="copy(text)">
    {{ copied ? 'Copied' : 'Copy' }}
    <span class="sr-only" aria-live="polite">{{ copied ? 'Copied to the clipboard' : '' }}</span>
  </button>
</template>
