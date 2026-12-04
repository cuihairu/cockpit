// Theme skins: whole-screen neutral palette (background/surface/border/text) presets, orthogonal to the themePresets accent colors.
//
// Positioning difference:
// - Theme color (themePresets) decides the hue of **accent elements** such as buttons, tags, and selected states
// - Skin (this file) decides the **neutral palette** and the overall warm/cool tone of backgrounds, panels, borders, and text
//
// The two combine orthogonally: any theme color × any skin × light/dark/auto mode all hold.
// Skin values land on <html> as CSS variables (SettingsContext calls applySkinVars to write them),
// and App.less's @bg-color/@surface-color/... reference these variables, so switching skins
// only changes one set of variables without recompiling the stylesheet; App.tsx's antd tokens use the same resolveSkinTokens,
// keeping component-library colors in sync with hand-written CSS.
//
// Mobile uses the same names and values (mobile/lib/theme/app_theme.dart); both ends share the same skin contract.

export type SkinMode = 'light' | 'dark'

export interface SkinPalette {
  /** Page background color */
  bg: string
  /** Card/panel surface (in light mode also serves as the top bar and sidebar background) */
  surface: string
  /** Secondary surface (table headers, striped rows) */
  surfaceAlt: string
  /** Primary border */
  border: string
  /** Even weaker divider (table row separation) */
  borderSoft: string
  /** Primary text */
  text: string
  /** Secondary text (column headers, helper text) */
  textMuted: string
  /** Input background color */
  inputBg: string
  /** Accent color opacity for row/menu hover states (follows the theme color; the skin only sets the intensity) */
  hoverAlpha: number
}

export interface ThemeSkin {
  key: string
  name: string
  /** One-line description, used as the settings page card subtitle */
  description: string
  light: SkinPalette
  dark: SkinPalette
}

export const THEME_SKINS: ThemeSkin[] = [
  {
    key: 'default',
    name: '默认 · 雾白',
    description: '冷中性灰，历史默认观感',
    light: {
      bg: '#f8fafc',
      surface: '#ffffff',
      surfaceAlt: '#ffffff',
      border: '#e2e8f0',
      borderSoft: '#e2e8f0',
      text: '#0f172a',
      textMuted: '#64748b',
      inputBg: '#ffffff',
      hoverAlpha: 0.03,
    },
    dark: {
      bg: '#0c0e14',
      surface: '#141620',
      surfaceAlt: '#141620',
      border: 'rgba(255, 255, 255, 0.06)',
      borderSoft: 'rgba(255, 255, 255, 0.04)',
      text: '#e2e8f0',
      textMuted: '#94a3b8',
      inputBg: '#141620',
      hoverAlpha: 0.05,
    },
  },
  {
    key: 'midnight',
    name: '深邃 · 夜航',
    description: '靛蓝夜幕，运维台气质',
    light: {
      bg: '#f2f5fa',
      surface: '#ffffff',
      surfaceAlt: '#f7f9fc',
      border: '#dbe3ee',
      borderSoft: '#e8edf5',
      text: '#16233b',
      textMuted: '#5f7192',
      inputBg: '#ffffff',
      hoverAlpha: 0.05,
    },
    dark: {
      bg: '#070d1a',
      surface: '#0e1729',
      surfaceAlt: '#101b30',
      border: 'rgba(148, 180, 255, 0.14)',
      borderSoft: 'rgba(148, 180, 255, 0.09)',
      text: '#dbe7ff',
      textMuted: '#8296bd',
      inputBg: '#0e1729',
      hoverAlpha: 0.08,
    },
  },
  {
    key: 'eyecare',
    name: '护眼 · 米纸',
    description: '暖米纸色，久看不刺眼',
    light: {
      bg: '#f4efe4',
      surface: '#fbf7ee',
      surfaceAlt: '#f7f2e7',
      border: '#ded2ba',
      borderSoft: '#e7ddc9',
      text: '#3b342a',
      textMuted: '#7b6f5b',
      inputBg: '#fbf7ee',
      hoverAlpha: 0.07,
    },
    dark: {
      bg: '#1a1712',
      surface: '#241f19',
      surfaceAlt: '#272119',
      border: 'rgba(226, 205, 168, 0.18)',
      borderSoft: 'rgba(226, 205, 168, 0.11)',
      text: '#e8dfcd',
      textMuted: '#a3937a',
      inputBg: '#241f19',
      hoverAlpha: 0.07,
    },
  },
  {
    key: 'graphite',
    name: '石墨 · 曜岩',
    description: '零色相纯灰，最保守的底色',
    light: {
      bg: '#f4f4f5',
      surface: '#ffffff',
      surfaceAlt: '#fafafa',
      border: '#e4e4e7',
      borderSoft: '#ededf0',
      text: '#18181b',
      textMuted: '#71717a',
      inputBg: '#ffffff',
      hoverAlpha: 0.04,
    },
    dark: {
      bg: '#131313',
      surface: '#1c1c1e',
      surfaceAlt: '#1f1f21',
      border: 'rgba(255, 255, 255, 0.1)',
      borderSoft: 'rgba(255, 255, 255, 0.06)',
      text: '#ededf0',
      textMuted: '#9b9ba3',
      inputBg: '#1c1c1e',
      hoverAlpha: 0.05,
    },
  },
]

export const DEFAULT_THEME_SKIN = THEME_SKINS[0].key

// Invalid keys fall back to the default (Mist White, the historical look)
export const resolveThemeSkin = (key?: string | null): ThemeSkin =>
  THEME_SKINS.find((s) => s.key === key) ?? THEME_SKINS[0]

const HEX_COLOR = /^#([0-9a-f]{3}|[0-9a-f]{6})$/i

/** #rgb / #rrggbb → [r,g,b]; returns null on invalid format (the caller passes it through as-is) */
export const parseHexColor = (color: string): [number, number, number] | null => {
  const matched = HEX_COLOR.exec(color.trim())
  if (!matched) return null
  const body =
    matched[1].length === 3
      ? matched[1]
          .split('')
          .map((c) => c + c)
          .join('')
      : matched[1]
  return [
    parseInt(body.slice(0, 2), 16),
    parseInt(body.slice(2, 4), 16),
    parseInt(body.slice(4, 6), 16),
  ]
}

const clampByte = (n: number): string =>
  Math.max(0, Math.min(255, Math.round(n))).toString(16).padStart(2, '0')

/** Add alpha → rgba(). Returned as-is when already rgba()/a color function */
export const withAlpha = (color: string, alpha: number): string => {
  const rgb = parseHexColor(color)
  return rgb ? `rgba(${rgb[0]}, ${rgb[1]}, ${rgb[2]}, ${alpha})` : color
}

/** Darken toward black (0~1), for primary hover/text emphasis in light mode */
export const darkenColor = (color: string, amount: number): string => {
  const rgb = parseHexColor(color)
  if (!rgb) return color
  return `#${rgb.map((c) => clampByte(c * (1 - amount))).join('')}`
}

/** Lighten toward white (0~1), for primary hover/text emphasis in dark mode */
export const lightenColor = (color: string, amount: number): string => {
  const rgb = parseHexColor(color)
  if (!rgb) return color
  return `#${rgb.map((c) => clampByte(c + (255 - c) * amount)).join('')}`
}

/** Neutral palette for the current mode (incl. top bar/sidebar background) */
export const resolveSkinPalette = (skin: ThemeSkin, mode: SkinMode): SkinPalette =>
  mode === 'dark' ? skin.dark : skin.light

/** Top bar/sidebar background: same as the panel in light mode (layered on white), same as the page background in dark mode (one color across the whole screen) */
export const chromeColor = (palette: SkinPalette, mode: SkinMode): string =>
  mode === 'dark' ? palette.bg : palette.surface

/**
 * Skin + mode + accent color → the full set of CSS variables written to <html>.
 * App.less references them via var(--cockpit-*, fallback); before the variables are ready it falls back to the historical hard-coded values.
 */
export const buildSkinVars = (
  skin: ThemeSkin,
  mode: SkinMode,
  primary: string,
): Record<string, string> => {
  const palette = resolveSkinPalette(skin, mode)
  const onDark = mode === 'dark'
  return {
    '--cockpit-bg': palette.bg,
    '--cockpit-surface': palette.surface,
    '--cockpit-surface-alt': palette.surfaceAlt,
    '--cockpit-border': palette.border,
    '--cockpit-border-soft': palette.borderSoft,
    '--cockpit-text': palette.text,
    '--cockpit-text-muted': palette.textMuted,
    '--cockpit-input-bg': palette.inputBg,
    '--cockpit-chrome': chromeColor(palette, mode),
    '--cockpit-hover': withAlpha(primary, palette.hoverAlpha),
    // Accent-derived values: hue comes from the theme color preset, intensity comes from the mode (dark mode switches to lightening to keep readability)
    '--cockpit-primary': primary,
    '--cockpit-primary-hover': onDark ? lightenColor(primary, 0.18) : darkenColor(primary, 0.18),
    '--cockpit-primary-strong': onDark ? lightenColor(primary, 0.42) : darkenColor(primary, 0.24),
    '--cockpit-primary-soft': withAlpha(primary, 0.1),
    '--cockpit-primary-faint': withAlpha(primary, 0.06),
    '--cockpit-primary-border': withAlpha(primary, 0.2),
  }
}

export interface SkinTokens {
  /** Top bar/sidebar background color */
  chrome: string
  bg: string
  surface: string
  surfaceAlt: string
  border: string
  borderSoft: string
  text: string
  textMuted: string
  inputBg: string
  hover: string
}

/** antd ConfigProvider tokens: same source as the CSS variables, so component-library colors never drift from hand-written styles */
export const resolveSkinTokens = (
  skinKey: string | undefined,
  mode: SkinMode,
  primary: string,
): SkinTokens => {
  const skin = resolveThemeSkin(skinKey)
  const palette = resolveSkinPalette(skin, mode)
  return {
    chrome: chromeColor(palette, mode),
    bg: palette.bg,
    surface: palette.surface,
    surfaceAlt: palette.surfaceAlt,
    border: palette.border,
    borderSoft: palette.borderSoft,
    text: palette.text,
    textMuted: palette.textMuted,
    inputBg: palette.inputBg,
    hover: withAlpha(primary, palette.hoverAlpha),
  }
}