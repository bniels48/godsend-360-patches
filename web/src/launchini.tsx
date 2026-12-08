import { useCallback, useEffect, useRef, useState } from 'react'
import {
  applyLaunchIni, deleteLaunchIni, getLaunchIni, getLaunchIniFile, saveLaunchIni,
  type LaunchIniState,
} from './api'
import { useI18n } from './i18n'

// "" is the console's live launch.ini; anything else is a file in launch_ini.
const LIVE = ''
// Mirrors services/launchini: letters, digits, space and . _ - ( ) +, ending in .ini.
const nameOk = (name: string) => /^[A-Za-z0-9][A-Za-z0-9 _().+-]{0,59}\.ini$/i.test(name) && name.toLowerCase() !== 'launch.ini'
const errorText = (error: unknown) => (error instanceof Error ? error.message : 'Unknown error')

export function LaunchIniManager({ xboxIp }: { xboxIp: string }) {
  const { t } = useI18n()
  const [state, setState] = useState<LaunchIniState | null>(null)
  const [selected, setSelected] = useState<string>(LIVE)
  const [text, setText] = useState('')
  const [saved, setSaved] = useState('')
  const [newName, setNewName] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const fileInput = useRef<HTMLInputElement>(null)
  const dirty = text !== saved

  const open = useCallback(async (name: string) => {
    const content = await getLaunchIniFile(xboxIp, name)
    setSelected(name); setText(content); setSaved(content)
  }, [xboxIp])

  // Loads the list, then opens the applied profile (or the first, or the live file).
  const load = useCallback(async (prefer?: string) => {
    const next = await getLaunchIni(xboxIp)
    setState(next)
    const names = next.profiles.map(profile => profile.name)
    const pick = prefer !== undefined && (prefer === LIVE || names.includes(prefer)) ? prefer
      : names.includes(next.applied) ? next.applied
      : names[0] ?? LIVE
    await open(pick)
  }, [xboxIp, open])

  async function run(work: () => Promise<void>) {
    setBusy(true); setError(''); setNotice('')
    try { await work() } catch (cause) { setError(errorText(cause)) } finally { setBusy(false) }
  }

  useEffect(() => {
    if (!xboxIp) return
    void run(() => load())
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [xboxIp])

  function choose(name: string) {
    if (name === selected) return
    if (dirty && !window.confirm(t('launchIniDiscard'))) return
    void run(() => open(name))
  }

  const apply = () => run(async () => {
    const result = await applyLaunchIni(xboxIp, selected)
    const extra = [result.theme_changed ? t('launchIniThemeChanged', { theme: result.theme }) : '', ...(result.warnings ?? [])].filter(Boolean)
    await load(selected)
    setNotice([t('launchIniAppliedNotice', { name: result.applied }), ...extra].join(' '))
  })

  const save = () => run(async () => {
    await saveLaunchIni(xboxIp, selected, text, true)
    await load(selected)
    setNotice(selected === LIVE ? t('launchIniSavedLive') : t('launchIniSavedNotice', { name: selected }))
  })

  const saveAs = () => run(async () => {
    const name = newName.trim()
    if (!nameOk(name)) throw new Error(t('launchIniBadName'))
    const exists = state?.profiles.some(profile => profile.name.toLowerCase() === name.toLowerCase())
    if (exists && !window.confirm(t('launchIniConfirmOverwrite', { name }))) return
    await saveLaunchIni(xboxIp, name, text, Boolean(exists))
    setNewName('')
    await load(name)
    setNotice(t('launchIniSavedNotice', { name }))
  })

  const remove = () => {
    if (selected === LIVE || !window.confirm(t('launchIniConfirmDelete', { name: selected }))) return
    void run(async () => {
      await deleteLaunchIni(xboxIp, selected)
      await load()
      setNotice(t('launchIniDeletedNotice', { name: selected }))
    })
  }

  const upload = (files: FileList | null) => {
    const picked = Array.from(files ?? [])
    if (fileInput.current) fileInput.current.value = ''
    if (!picked.length) return
    void run(async () => {
      let sent = 0
      let last = ''
      for (const file of picked) {
        if (!nameOk(file.name)) throw new Error(`${file.name}: ${t('launchIniBadName')}`)
        const exists = state?.profiles.some(profile => profile.name.toLowerCase() === file.name.toLowerCase())
        if (exists && !window.confirm(t('launchIniConfirmOverwrite', { name: file.name }))) continue
        await saveLaunchIni(xboxIp, file.name, await file.text(), Boolean(exists))
        sent++; last = file.name
      }
      await load(last || selected)
      if (sent) setNotice(t('launchIniUploaded', { count: sent }))
    })
  }

  const profiles = state?.profiles ?? []
  const isLive = selected === LIVE
  return <div className="page-content tool-page">
    <div className="page-intro"><span className="eyebrow">XBOX / LAUNCH.INI</span><h1>{t('launchIniTitle')}</h1><p>{t('launchIniDescription')}</p></div>
    {!xboxIp ? <div className="empty-state panel-message"><p>{t('xboxRequired')}</p></div> : <section className="tool-panel">
      <div className="ini-status">
        <span><small>{t('launchIniApplied')}</small><strong>{state?.applied || t('launchIniNone')}</strong></span>
        {state?.theme && <span><small>{t('launchIniTheme')}</small><strong>{state.theme}</strong></span>}
      </div>
      {state && !state.folder_exists && <p className="tool-hint">{t('launchIniNoFolder')}</p>}
      <div className="tool-actions">
        <label className="compact-field grow"><span>{t('launchIniProfile')}</span>
          <select value={selected} disabled={busy} onChange={event => choose(event.target.value)}>
            {profiles.map(profile => <option key={profile.name} value={profile.name}>{profile.name}{profile.name === state?.applied ? ` (${t('launchIniAppliedTag')})` : ''}</option>)}
            <option value={LIVE}>{t('launchIniCurrentFile')}</option>
          </select>
        </label>
        <button className="button primary" disabled={busy || isLive || dirty} onClick={() => void apply()}>{t('launchIniApply')}</button>
        <button className="button secondary" disabled={busy} onClick={() => fileInput.current?.click()}>{t('launchIniUpload')}</button>
        <button className="button secondary" disabled={busy} onClick={() => void run(() => load(selected))}>{t('launchIniRefresh')}</button>
        <button className="button danger" disabled={busy || isLive} onClick={remove}>{t('launchIniDelete')}</button>
        <input ref={fileInput} type="file" accept=".ini" multiple hidden onChange={event => upload(event.target.files)} />
      </div>
      {dirty && <p className="tool-hint">{t('launchIniUnsaved')}</p>}
      <div className="ini-editor-wrap">
        <span className="eyebrow">{t('launchIniEditor')}{isLive ? '' : ` / ${selected}`}</span>
        <textarea className="ini-editor" spellCheck={false} wrap="off" aria-label={t('launchIniEditor')} value={text} disabled={busy && !text} onChange={event => setText(event.target.value)} />
      </div>
      <div className="tool-actions">
        <button className="button primary" disabled={busy || !dirty} onClick={() => void save()}>{t('launchIniSave')}</button>
        <label className="compact-field grow"><span>{t('launchIniNewName')}</span><input value={newName} onChange={event => setNewName(event.target.value)} placeholder="Kids_Mode.ini" /></label>
        <button className="button secondary" disabled={busy || !newName.trim()} onClick={() => void saveAs()}>{t('launchIniSaveAs')}</button>
      </div>
      {error && <p className="inline-error">{error}</p>}
      {notice && <p className="connection-message success ini-notice">{notice}</p>}
    </section>}
  </div>
}
