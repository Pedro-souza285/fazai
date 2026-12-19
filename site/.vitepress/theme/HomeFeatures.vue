<script setup lang="ts">
/**
 * Replaces VitePress's VPHomeFeatures (aliased in config.mts). Same `features` frontmatter; `state`
 * names the HUD state whose dot marks the card (design.md's state accents).
 */
import { useData, withBase } from 'vitepress'

const { frontmatter: fm } = useData()
const href = (link: string) => (/^[a-z]+:/i.test(link) ? link : withBase(link))
</script>

<template>
  <section v-if="fm.features" class="fz-features">
    <ul>
      <li v-for="f in fm.features" :key="f.title">
        <component :is="f.link ? 'a' : 'div'" class="fz-feature" :href="f.link ? href(f.link) : undefined">
          <span class="fz-feature-dot" :class="`fz-state-${f.state ?? 'thinking'}`" aria-hidden="true" />
          <h2 class="fz-feature-title">{{ f.title }}</h2>
          <p class="fz-feature-text">{{ f.details }}</p>
        </component>
      </li>
    </ul>
  </section>
</template>
