// Theme color presets: antd colorPrimary, the inline logo fill, and App.less's
// --cockpit-primary all share one color value, keeping the whole UI consistent.
export interface ThemePreset {
  key: string
  name: string
  color: string
}

export const THEME_PRESETS: ThemePreset[] = [
  { key: 'rose', name: '蔷薇红', color: '#e11d8f' },
  { key: 'blue', name: '远峰蓝', color: '#1677ff' },
  { key: 'cyan', name: '青碧', color: '#13c2c2' },
  { key: 'green', name: '翠绿', color: '#16a34a' },
  { key: 'purple', name: '罗兰紫', color: '#722ed1' },
  { key: 'orange', name: '落日橙', color: '#fa8c16' },
]

export const DEFAULT_THEME_COLOR = THEME_PRESETS[0].key

// Invalid key falls back to the default (rose, i.e. the historically hardcoded #e11d8f, so the existing look is unchanged)
export const resolveThemePreset = (key?: string | null): ThemePreset =>
  THEME_PRESETS.find((p) => p.key === key) ?? THEME_PRESETS[0]
