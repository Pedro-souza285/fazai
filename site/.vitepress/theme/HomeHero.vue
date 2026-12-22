<script setup lang="ts">
/**
 * Replaces VitePress's VPHomeHero (aliased in config.mts). The headline and the install tabs share
 * the first row; the capsule demo runs the full width below them. Copy lives in docs/index.md.
 */
import { useData } from 'vitepress'
import HudDemo from './HudDemo.vue'
import InstallBox from './InstallBox.vue'

const { frontmatter: fm } = useData()
</script>

<template>
  <section v-if="fm.hero" class="fz-hero">
    <div class="fz-hero-copy">
      <p class="fz-hero-name">{{ fm.hero.name }}<span class="fz-hero-gloss">{{ fm.hero.gloss }}</span></p>
      <h1 class="fz-hero-title">{{ fm.hero.text }}</h1>
    </div>
    <div class="fz-hero-side">
      <p class="fz-hero-tagline">{{ fm.hero.tagline }}</p>
      <InstallBox />
    </div>
    <HudDemo class="fz-hero-demo" :steps="fm.steps" />
  </section>
</template>
