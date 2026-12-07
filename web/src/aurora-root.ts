// Single source of truth for the Aurora install root.
//
// The root appears in several places in the UI (library browsing, artwork
// sync, the Aurora script install destination). Previously each kept its own
// copy with a hardcoded /Hdd1/Aurora default, so a console whose Aurora lives
// anywhere else had to be told repeatedly. These helpers keep one value in
// localStorage for first paint and in webui-settings.json for every browser.
import { getArtworkSyncConfig, getWebUISettings, saveWebUISettings } from './api'

export const DEFAULT_AURORA_ROOT = '/Hdd1/Aurora'

const storageKey = 'godsend.auroraRoot'

/** Trim trailing slashes and normalise separators; falls back to the default. */
export function normalizeAuroraRoot(root: string): string {
  const trimmed = (root || '').trim().replace(/\\/g, '/').replace(/\/+$/, '')
  return trimmed || DEFAULT_AURORA_ROOT
}

/** Where the GODsend Aurora scripts belong, given an install root. */
export function auroraScriptsPath(root: string): string {
  return `${normalizeAuroraRoot(root)}/User/Scripts/Utility/GODSend`
}

/** Synchronous read for first paint. Empty string when nothing is stored. */
export function storedAuroraRoot(): string {
  try { return localStorage.getItem(storageKey) || '' }
  catch { return '' }
}

/** Persist the root for this browser and for every other one. */
export function rememberAuroraRoot(root: string): string {
  const next = normalizeAuroraRoot(root)
  try { localStorage.setItem(storageKey, next) } catch { /* Storage may be disabled. */ }
  void saveWebUISettings({ aurora_root: next }).catch(() => { /* Server-side copy is best effort. */ })
  return next
}

/**
 * Best known root: the server-side setting made in Configuration, then the
 * older artwork-sync config, then this browser's copy if the server is unreachable. Empty
 * string when nothing anywhere knows it, so callers can still auto-discover.
 */
export async function resolveAuroraRoot(): Promise<string> {
  const [settings, artwork] = await Promise.all([
    getWebUISettings().catch(() => null),
    getArtworkSyncConfig().catch(() => null),
  ])
  const configured = (settings && settings.aurora_root) || (artwork && artwork.aurora_root) || ''
  if (configured) {
    try { localStorage.setItem(storageKey, configured) } catch { /* Storage may be disabled. */ }
    return configured
  }
  return storedAuroraRoot()
}
