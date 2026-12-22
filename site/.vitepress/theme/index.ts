import DefaultTheme from 'vitepress/theme'
import type { Theme } from 'vitepress'
import '@fontsource-variable/inter'
import './style.css'

// The hero and the sections under it are the brand's own components, aliased in config.mts.
export default {
  extends: DefaultTheme,
} satisfies Theme
