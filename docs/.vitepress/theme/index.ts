// cockpit docs theme — default theme + brand palette (custom.css in this directory).
// VitePress discovers this file automatically; no import needed in config.mts.
// home-hero-after slot: mounts the UI preview carousel (Screenshots.vue) under the home hero.
import { h } from 'vue'
import type { Theme } from 'vitepress'
import DefaultTheme from 'vitepress/theme'
import Screenshots from './Screenshots.vue'
import './custom.css'

export default {
  extends: DefaultTheme,
  Layout: () =>
    h(DefaultTheme.Layout, null, {
      'home-hero-after': () => h(Screenshots),
    }),
} satisfies Theme
