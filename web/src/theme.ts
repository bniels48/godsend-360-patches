// Accent colour schemes. The choice is stored on the server (so every device
// matches) and mirrored in localStorage so the first paint already has it.
export const ACCENTS = ['xbox', 'cyan', 'magenta', 'yellow', 'red', 'blue', 'violet', 'orange'] as const
export type Accent = typeof ACCENTS[number]
export const DEFAULT_ACCENT: Accent = 'xbox'

const storageKey = 'godsend.accent'

export function isAccent(value: unknown): value is Accent {
  return typeof value === 'string' && (ACCENTS as readonly string[]).includes(value)
}

export function applyAccent(value: unknown): Accent {
  const accent = isAccent(value) ? value : DEFAULT_ACCENT
  document.documentElement.dataset.accent = accent
  try { localStorage.setItem(storageKey, accent) } catch { /* Storage can be disabled. */ }
  return accent
}

export function storedAccent(): Accent {
  try {
    const value = localStorage.getItem(storageKey)
    return isAccent(value) ? value : DEFAULT_ACCENT
  } catch { return DEFAULT_ACCENT }
}
