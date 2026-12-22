<script setup lang="ts">
import { withBase } from 'vitepress'

defineProps<{ to: { text: string; link: string } }>()
const href = (link: string) => (/^[a-z]+:/i.test(link) ? link : withBase(link))
</script>

<template>
  <a class="fz-link" :href="href(to.link)">{{ to.text }}</a>
</template>
