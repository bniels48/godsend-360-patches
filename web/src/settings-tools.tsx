import { useCallback, useEffect, useRef, useState } from 'react'
import { ACCENTS, applyAccent, storedAccent, type Accent } from './theme'
import { DLXB_SETTING_EVENT, clearServerData, getArtworkSyncConfig, getCacheStatus, getDataStatus, getWebUISettings, refreshCaches, saveArtworkSyncConfig, saveWebUISettings, signInInternetArchive, testXboxCredentials, uploadAuroraScripts, type CacheStatus, type DataStatus } from './api'
import { useI18n, type TranslationKey } from './i18n'
import { VpnPanel } from './vpn-panel'
import { DEFAULT_AURORA_ROOT, auroraScriptsPath, rememberAuroraRoot, resolveAuroraRoot, storedAuroraRoot } from './aurora-root'

function errorText(cause: unknown): string { return cause instanceof Error ? cause.message : String(cause) }

export function ServerTools({ xboxIp, serverUrl }: { xboxIp: string; serverUrl: string }) {
  const { t } = useI18n()
  const [cache, setCache] = useState<CacheStatus>({})
  const [data, setData] = useState<DataStatus | null>(null)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [busy, setBusy] = useState(false)
  const [scriptsDir, setScriptsDir] = useState('')
  const [remotePath, setRemotePath] = useState(() => auroraScriptsPath(storedAuroraRoot()))
  const remotePathTouched = useRef(false)
  const [serverIp, setServerIp] = useState(() => new URL(serverUrl || window.location.origin).hostname)
  const [serverPort, setServerPort] = useState(() => serverUrl ? new URL(serverUrl).port || '8080' : '8080')
  const [ftpUser, setFtpUser] = useState('')
  const [ftpPassword, setFtpPassword] = useState('')
  const [ftpTest, setFtpTest] = useState<{ ok: boolean; log: string[] } | null>(null)
  const [testingFtp, setTestingFtp] = useState(false)
  const [artworkRoot, setArtworkRoot] = useState(() => storedAuroraRoot() || DEFAULT_AURORA_ROOT)
  const [artworkEnabled, setArtworkEnabled] = useState(false)
  const [artworkMessage, setArtworkMessage] = useState('')
  const [artworkBusy, setArtworkBusy] = useState(false)
  const [cfSolver, setCfSolver] = useState('')
  const [cfBusy, setCfBusy] = useState(false)
  const [cfMessage, setCfMessage] = useState('')
  const [dlxbEnabled, setDlxbEnabled] = useState(false)
  const [cleanupMinutes, setCleanupMinutes] = useState('-1')
  const [cleanupBusy, setCleanupBusy] = useState(false)
  const [cleanupMessage, setCleanupMessage] = useState('')
  const [dlxbBusy, setDlxbBusy] = useState(false)
  // Credential inputs start empty every time: the server never sends stored
  // values back, only whether each one is set.
  const [iaEmail, setIaEmail] = useState('')
  const [iaPassword, setIaPassword] = useState('')
  const [iaCookieSet, setIaCookieSet] = useState(false)
  const [iaAuthSet, setIaAuthSet] = useState(false)
  const [iaBusy, setIaBusy] = useState(false)
  const [iaMessage, setIaMessage] = useState('')

  const load = useCallback(async () => {
    try {
      const [nextCache, nextData] = await Promise.all([getCacheStatus(), getDataStatus()])
      setCache(nextCache); setData(nextData); setError('')
    } catch (cause) { setError(errorText(cause)) }
  }, [serverUrl])
  useEffect(() => { void load() }, [load])
  useEffect(() => {
    const url = new URL(serverUrl || window.location.origin)
    setServerIp(url.hostname); setServerPort(serverUrl ? url.port || '8080' : '8080')
  }, [serverUrl])
  useEffect(() => {
    let active = true
    void (async () => {
      const [enabled, root] = await Promise.all([
        getArtworkSyncConfig().then(config => config.enabled).catch(() => null),
        resolveAuroraRoot(),
      ])
      if (!active) return
      if (enabled !== null) setArtworkEnabled(enabled)
      if (!root) return
      setArtworkRoot(root)
      // Follow the configured root unless the destination was hand-edited.
      if (!remotePathTouched.current) setRemotePath(auroraScriptsPath(root))
    })()
    return () => { active = false }
  }, [serverUrl])

  async function perform(action: () => Promise<void>, success: string) {
    setBusy(true); setError(''); setNotice('')
    try { await action(); setNotice(success); await load() }
    catch (cause) { setError(errorText(cause)) }
    finally { setBusy(false) }
  }
  const cacheRows = Object.entries(cache).sort(([a], [b]) => a.localeCompare(b))
  const validPort = Number.isInteger(Number(serverPort)) && Number(serverPort) >= 1 && Number(serverPort) <= 65535

  async function testCredentials() {
    setTestingFtp(true); setFtpTest(null); setError('')
    try { setFtpTest(await testXboxCredentials(xboxIp, ftpUser.trim(), ftpPassword)) }
    catch (cause) { setError(errorText(cause)) }
    finally { setTestingFtp(false) }
  }

  const [accent, setAccent] = useState<Accent>(storedAccent)
  const [transport, setTransport] = useState('auto')
  const [transportLocked, setTransportLocked] = useState(false)
  const [transportMessage, setTransportMessage] = useState('')

  async function chooseAccent(next: Accent) {
    setAccent(applyAccent(next))
    try { await saveWebUISettings({ accent: next }) } catch { /* Kept locally; the server may be older. */ }
  }

  async function chooseTransport(next: string) {
    setTransportMessage('')
    try {
      const saved = await saveWebUISettings({ xbox_transport: next })
      setTransport(saved.xbox_transport || next)
      setTransportMessage(t('transportSaved'))
    } catch (cause) { setTransportMessage(errorText(cause)) }
  }

  useEffect(() => {
    let active = true
    void getWebUISettings()
      .then(stored => {
        if (!active) return
        setCfSolver(stored.cf_solver_url || '')
        setDlxbEnabled(Boolean(stored.dlxb_enabled))
        setCleanupMinutes(String(stored.completed_cleanup_minutes ?? -1))
        setIaCookieSet(Boolean(stored.ia_cookie_set))
        setIaAuthSet(Boolean(stored.ia_authorization_set))
        if (stored.accent) setAccent(applyAccent(stored.accent))
        setTransport(stored.xbox_transport || 'auto')
        setTransportLocked(Boolean(stored.xbox_transport_locked))
      })
      .catch(() => { /* Older servers have no settings endpoint. */ })
    return () => { active = false }
  }, [serverUrl])

  async function saveSolver() {
    setCfBusy(true); setCfMessage('')
    try {
      const saved = await saveWebUISettings({ cf_solver_url: cfSolver.trim() })
      const next = saved.cf_solver_url || ''
      setCfSolver(next)
      setCfMessage(next ? t('cfSolverSaved') : t('cfSolverDisabled'))
    } catch (cause) { setCfMessage(errorText(cause)) }
    finally { setCfBusy(false) }
  }

  async function saveCleanup() {
    const minutes = Number(cleanupMinutes)
    if (!Number.isInteger(minutes) || minutes < -1 || minutes > 525600) { setCleanupMessage(t('cleanupInvalid')); return }
    setCleanupBusy(true); setCleanupMessage('')
    try {
      const saved = await saveWebUISettings({ completed_cleanup_minutes: minutes })
      const next = saved.completed_cleanup_minutes ?? minutes
      setCleanupMinutes(String(next))
      setCleanupMessage(next < 0 ? t('cleanupSavedNever') : next === 0 ? t('cleanupSavedNow') : t('cleanupSavedDelay', { minutes: next }))
    } catch (cause) { setCleanupMessage(errorText(cause)) }
    finally { setCleanupBusy(false) }
  }

  async function toggleDlxb(next: boolean) {
    setDlxbBusy(true)
    try {
      const saved = await saveWebUISettings({ dlxb_enabled: next })
      const enabled = Boolean(saved.dlxb_enabled)
      setDlxbEnabled(enabled)
      window.dispatchEvent(new CustomEvent(DLXB_SETTING_EVENT, { detail: enabled }))
    } catch (cause) { setCfMessage(errorText(cause)) }
    finally { setDlxbBusy(false) }
  }

  async function signInIa() {
    if (!iaEmail.trim() || !iaPassword) { setIaMessage(t('iaNeedBoth')); return }
    setIaBusy(true); setIaMessage('')
    try {
      const saved = await signInInternetArchive(iaEmail.trim(), iaPassword)
      setIaCookieSet(Boolean(saved.ia_cookie_set)); setIaAuthSet(Boolean(saved.ia_authorization_set))
      setIaMessage(t('iaSignedIn'))
    } catch (cause) { setIaMessage(errorText(cause)) }
    finally { setIaPassword(''); setIaBusy(false) }
  }

  async function signOutIa() {
    setIaBusy(true); setIaMessage('')
    try {
      const saved = await saveWebUISettings({ ia_cookie: '', ia_authorization: '' })
      setIaCookieSet(Boolean(saved.ia_cookie_set)); setIaAuthSet(Boolean(saved.ia_authorization_set))
      setIaMessage(t('iaCleared'))
    } catch (cause) { setIaMessage(errorText(cause)) }
    finally { setIaBusy(false) }
  }

  async function saveArtworkConfig() {
    setArtworkBusy(true); setArtworkMessage('')
    try {
      const root = rememberAuroraRoot(artworkRoot)
      setArtworkRoot(root)
      if (!remotePathTouched.current) setRemotePath(auroraScriptsPath(root))
      await saveArtworkSyncConfig({ enabled: artworkEnabled, xbox_ip: xboxIp, aurora_root: root })
      setArtworkMessage(t('artworkSyncSaved'))
    } catch (cause) { setArtworkMessage(errorText(cause)) }
    finally { setArtworkBusy(false) }
  }

  return <div className="settings-tools">
    <section className="settings-panel appearance-panel">
      <div className="section-heading"><div><span className="eyebrow">GODSEND</span><h2>{t('appearanceTitle')}</h2></div><span className="accent-swatch" aria-hidden="true" /></div>
      <p>{t('appearanceHint')}</p>
      <div className="settings-grid"><label className="field"><span>{t('accentColor')}</span><select value={accent} onChange={event => void chooseAccent(event.target.value as Accent)}>{ACCENTS.map(id => <option key={id} value={id}>{t(`accent_${id}` as TranslationKey)}</option>)}</select></label></div>
    </section>
    <section className="settings-panel transport-panel">
      <div className="section-heading"><div><span className="eyebrow">XBOX 360</span><h2>{t('transportTitle')}</h2></div></div>
      <p>{t('transportHint')}</p>
      <div className="settings-grid"><label className="field"><span>{t('transportMode')}</span><select value={transport} disabled={transportLocked} onChange={event => void chooseTransport(event.target.value)}>{['auto', 'ftp', 'xbdm'].map(id => <option key={id} value={id}>{t(`transport_${id}` as TranslationKey)}</option>)}</select></label></div>
      {transportLocked && <p className="connection-message">{t('transportLocked')}</p>}
      {transportMessage && <p className="connection-message">{transportMessage}</p>}
    </section>
    <section className="settings-panel maintenance-panel">
      <div className="section-heading"><div><span className="eyebrow">GODSEND</span><h2>{t('serverMaintenance')}</h2></div><button className="button secondary" disabled={busy} onClick={() => void load()}>{t('refresh')}</button></div>
      <p>{t('serverMaintenanceHint')}</p>
      <div className="maintenance-metrics"><span>{t('activeJobsCount', { count: data?.active_jobs ?? '—' })}</span><span>{t('pendingFtpCount', { count: data?.pending_ftp_jobs ?? '—' })}</span><span>{t('localDataSize', { size: data ? `${(data.local_data_bytes / 1048576).toFixed(1)} MB` : '—' })}</span></div>
      {cacheRows.length > 0 && <div className="cache-list">{cacheRows.map(([platform, status]) => <div key={platform}><strong>{platform}</strong><span>{status.state} · {status.loaded}/{status.total} · {t('manyTitles', { count: status.games })}</span></div>)}</div>}
      <div className="maintenance-actions"><button className="button secondary" disabled={busy} onClick={() => void perform(refreshCaches, t('cacheRefreshStarted'))}>{t('refreshAllCaches')}</button><button className="button danger" disabled={busy} onClick={() => { if (window.confirm(t('confirmClearServerData'))) void perform(clearServerData, t('serverDataCleared')) }}>{t('clearServerData')}</button></div>
      {error && <p className="inline-error">{error}</p>}{notice && <p className="connection-message success">{notice}</p>}
    </section>
    <section className="settings-panel scripts-panel">
      <div className="section-heading"><div><span className="eyebrow">AURORA</span><h2>{t('installAuroraScripts')}</h2></div></div>
      <p>{t('installAuroraScriptsHint')}</p>
      <div className="settings-grid"><label className="field"><span>{t('scriptsDirectory')}</span><input value={scriptsDir} onChange={event => setScriptsDir(event.target.value)} placeholder="/srv/godsend/aurora-scripts" /></label><label className="field"><span>{t('scriptsDestination')}</span><input value={remotePath} onChange={event => { remotePathTouched.current = true; setRemotePath(event.target.value) }} /></label><label className="field"><span>{t('serverIpForXbox')}</span><input value={serverIp} onChange={event => setServerIp(event.target.value)} inputMode="decimal" /></label><label className="field"><span>{t('serverPortForXbox')}</span><input value={serverPort} onChange={event => setServerPort(event.target.value)} inputMode="numeric" /></label></div>
      <div className="maintenance-actions"><button className="button primary" disabled={busy || !xboxIp || !scriptsDir.trim() || !remotePath.startsWith('/') || !serverIp.trim() || !validPort} onClick={() => void perform(() => uploadAuroraScripts(xboxIp, scriptsDir.trim(), remotePath.trim(), serverIp.trim(), serverPort.trim()), t('scriptsQueued'))}>{t('uploadScripts')}</button></div>
    </section>
    <section className="settings-panel artwork-sync-panel">
      <div className="section-heading"><div><span className="eyebrow">AURORA</span><h2>{t('artworkSyncTitle')}</h2></div></div>
      <p>{t('artworkSyncHint')}</p>
      <div className="settings-grid"><label className="field"><span>{t('auroraRoot')}</span><input value={artworkRoot} onChange={event => setArtworkRoot(event.target.value)} onBlur={() => { const root = rememberAuroraRoot(artworkRoot); setArtworkRoot(root); if (!remotePathTouched.current) setRemotePath(auroraScriptsPath(root)) }} placeholder={DEFAULT_AURORA_ROOT} /></label><label className="check-field"><input type="checkbox" checked={artworkEnabled} onChange={event => setArtworkEnabled(event.target.checked)} />{t('autoArtworkAfterFtp')}</label></div>
      <div className="maintenance-actions"><button className="button primary" disabled={artworkBusy || !xboxIp || !/^\/[A-Za-z0-9]+\//.test(artworkRoot.trim())} onClick={() => void saveArtworkConfig()}>{t('saveArtworkSync')}</button></div>
      {artworkMessage && <p className="connection-message">{artworkMessage}</p>}
    </section>
    <section className="settings-panel cf-solver-panel">
      <div className="section-heading"><div><span className="eyebrow">SOURCES</span><h2>{t('cfSolverTitle')}</h2></div></div>
      <p>{t('cfSolverHint')}</p>
      <div className="settings-form"><label className="field"><span>{t('cfSolverUrl')}</span><input type="url" inputMode="url" value={cfSolver} onChange={event => setCfSolver(event.target.value)} placeholder="http://127.0.0.1:8191/v1" /></label><button className="button primary" disabled={cfBusy} onClick={() => void saveSolver()}>{cfBusy ? t('connecting') : t('saveSolver')}</button></div>
      {cfMessage && <p className="connection-message">{cfMessage}</p>}
    </section>
    <VpnPanel />
    <section className="settings-panel cleanup-panel">
      <div className="section-heading"><div><span className="eyebrow">QUEUE</span><h2>{t('cleanupTitle')}</h2></div></div>
      <p>{t('cleanupHint')}</p>
      <div className="settings-form"><label className="field"><span>{t('cleanupMinutes')}</span><input type="number" inputMode="numeric" min={-1} max={525600} step={1} value={cleanupMinutes} onChange={event => setCleanupMinutes(event.target.value)} /></label><button className="button primary" disabled={cleanupBusy} onClick={() => void saveCleanup()}>{t('cleanupSave')}</button></div>
      {cleanupMessage && <p className="connection-message">{cleanupMessage}</p>}
    </section>
    <section className="settings-panel catalog-sources-panel">
      <div className="section-heading"><div><span className="eyebrow">SOURCES</span><h2>{t('catalogSourcesTitle')}</h2></div></div>
      <p>{t('dlxbHint')}</p>
      <div className="settings-grid"><label className="check-field"><input type="checkbox" checked={dlxbEnabled} disabled={dlxbBusy} onChange={event => void toggleDlxb(event.target.checked)} />{t('dlxbToggle')}</label></div>
    </section>
    <section className="settings-panel ia-credentials-panel">
      <div className="section-heading"><div><span className="eyebrow">SOURCES</span><h2>{t('iaTitle')}</h2></div></div>
      <p>{t('iaHint')}</p>
      <p className={iaCookieSet || iaAuthSet ? 'vpn-status up' : 'vpn-status down'}>{t(iaCookieSet || iaAuthSet ? 'iaStatusIn' : 'iaStatusOut')}</p>
      <form className="settings-grid" onSubmit={event => { event.preventDefault(); void signInIa() }}>
        <label className="field"><span>{t('iaEmail')}</span><input type="email" value={iaEmail} onChange={event => setIaEmail(event.target.value)} autoComplete="username" spellCheck={false} /></label>
        <label className="field"><span>{t('iaPassword')}</span><input type="password" value={iaPassword} onChange={event => setIaPassword(event.target.value)} autoComplete="current-password" /></label>
        <div className="maintenance-actions vpn-actions"><button className="button primary" type="submit" disabled={iaBusy}>{iaBusy ? t('iaSigningIn') : t('iaSignIn')}</button><button className="button secondary" type="button" disabled={iaBusy || (!iaCookieSet && !iaAuthSet)} onClick={() => void signOutIa()}>{t('iaClear')}</button></div>
      </form>
      {iaMessage && <p className="connection-message">{iaMessage}</p>}
    </section>
    <section className="settings-panel ftp-test-panel">
      <div className="section-heading"><div><span className="eyebrow">XBOX FTP</span><h2>{t('ftpCredentialTest')}</h2></div></div>
      <p>{t('ftpCredentialTestHint')}</p>
      <div className="settings-grid"><label className="field"><span>{t('ftpUsername')}</span><input value={ftpUser} onChange={event => setFtpUser(event.target.value)} autoComplete="username" placeholder={t('serverDefault')} /></label><label className="field"><span>{t('ftpPassword')}</span><input type="password" value={ftpPassword} onChange={event => setFtpPassword(event.target.value)} autoComplete="off" placeholder={t('serverDefault')} /></label></div>
      <div className="maintenance-actions"><button className="button secondary" disabled={!xboxIp || testingFtp} onClick={() => void testCredentials()}>{testingFtp ? t('testingFtp') : t('testFtpCredentials')}</button></div>
      {ftpTest && <pre className={ftpTest.ok ? 'ftp-test-result success' : 'ftp-test-result'}>{ftpTest.log.join('\n')}</pre>}
    </section>
  </div>
}
