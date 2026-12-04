export type UITheme = 'light' | 'dark' | 'auto'

export interface UISettings {
  siteName: string
  refreshInterval: number
  enableNotifications: boolean
  theme: UITheme
  // Theme color preset key (see theme/themePresets.ts); invalid values fall back to the default
  themeColor: string
  // Theme skin key (see theme/themeSkins.ts, a full-screen neutral palette preset); invalid values fall back to the default
  // Optional: older localStorage versions lack this field, normalizeSettings fills in the default
  themeSkin?: string
  compactMode: boolean
  showResourceCount: boolean
}

export interface SettingsContextType {
  settings: UISettings
  updateSettings: (patch: Partial<UISettings>) => void
  resolvedTheme: Exclude<UITheme, 'auto'>
}
