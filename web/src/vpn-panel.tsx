import { useCallback, useEffect, useState } from 'react'
import { applyVPN, getVPN, type VPNInfo } from './api'
import { useI18n } from './i18n'

function errorText(cause: unknown): string { return cause instanceof Error ? cause.message : String(cause) }

// Renews the PIA WireGuard config through the godsend-vpn helper on the server.
// Hidden when the helper is not installed. The password lives only in this
// component's state and is cleared after every attempt.
export function VpnPanel() {
  const { t } = useI18n()
  const [info, setInfo] = useState<VPNInfo | null>(null)
  const [loadError, setLoadError] = useState('')
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [region, setRegion] = useState('')
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const [ok, setOk] = useState(false)
  const [log, setLog] = useState<string[]>([])
  const [canForce, setCanForce] = useState(false)

  const load = useCallback(async (fillForm: boolean) => {
    try {
      const next = await getVPN()
      setInfo(next)
      setLoadError('')
      if (fillForm) {
        setUsername(next.username ?? '')
        setRegion(next.region || next.active_region || next.regions?.find(r => r.id === 'ca_toronto')?.id || '')
      }
    } catch (cause) { setLoadError(errorText(cause)) }
  }, [])

  useEffect(() => { void load(true) }, [load])

  async function submit(force = false) {
    if (!username.trim() || !password || !region) { setOk(false); setMessage(t('vpnNeedAll')); return }
    setBusy(true); setMessage(''); setLog([]); setCanForce(false)
    try {
      const result = await applyVPN({ username: username.trim(), password, region, force })
      setLog(result.log ?? [])
      if (result.ok) {
        setOk(true)
        setMessage(t('vpnDone', { region: result.region_name || region }))
      } else {
        setOk(false)
        setMessage(result.error || t('vpnRegionsFailed'))
        setCanForce(result.code === 'busy')
      }
    } catch (cause) { setOk(false); setMessage(errorText(cause)) }
    finally {
      setPassword('')
      setBusy(false)
      void load(false)
    }
  }

  if (!info || !info.installed) return loadError ? <section className="settings-panel vpn-panel"><div className="section-heading"><div><span className="eyebrow">VPN</span><h2>{t('vpnTitle')}</h2></div></div><p className="connection-message">{loadError}</p></section> : null

  const connected = Boolean(info.status?.connected)
  const regions = info.regions ?? []
  return <section className="settings-panel vpn-panel">
    <div className="section-heading"><div><span className="eyebrow">VPN</span><h2>{t('vpnTitle')}</h2></div></div>
    <p>{t('vpnHint')}</p>
    <p className={connected ? 'vpn-status up' : 'vpn-status down'}>{connected ? t('vpnStatusUp', { server: info.status?.endpoint ?? '' }) : t('vpnStatusDown')}{info.applied_at ? ` · ${t('vpnLastApplied', { when: new Date(info.applied_at).toLocaleString(), region: info.active_region_name ?? '' })}` : ''}</p>
    <form className="settings-grid" onSubmit={event => { event.preventDefault(); void submit() }}>
      <label className="field"><span>{t('vpnUsername')}</span><input value={username} onChange={event => setUsername(event.target.value)} autoComplete="username" spellCheck={false} placeholder="p1234567" /></label>
      <label className="field"><span>{t('vpnPassword')}</span><input type="password" value={password} onChange={event => setPassword(event.target.value)} autoComplete="current-password" /></label>
      <label className="field"><span>{t('vpnRegion')}</span><select value={region} onChange={event => setRegion(event.target.value)}>{regions.length === 0 && <option value="">{t('vpnRegionsFailed')}</option>}{regions.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}</select></label>
      <div className="maintenance-actions vpn-actions"><button className="button primary" type="submit" disabled={busy || regions.length === 0}>{busy ? t('vpnApplying') : t('vpnApply')}</button>{canForce && <button className="button secondary" type="button" disabled={busy} onClick={() => void submit(true)}>{t('vpnForce')}</button>}</div>
    </form>
    {message && <p className={ok ? 'connection-message success' : 'connection-message'}>{message}</p>}
    {log.length > 0 && <pre className={ok ? 'ftp-test-result success' : 'ftp-test-result'}>{log.join('\n')}</pre>}
  </section>
}
