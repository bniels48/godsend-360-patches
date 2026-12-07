import { Fragment, useCallback, useEffect, useRef, useState } from 'react'
import {
  backupAllSaves, convertIso, copyFtp, copySave, deleteFtp, deleteSave, discoverSaves, downloadBrowserArchive, downloadBrowserFile, downloadSave,
  discoverXboxContent, getFtpJobs, getServerPaths, getTitleUpdates, listFtp, listSaves, mkdirFtp, probeIso, refreshInstalledContent,
  queueContent, removeFtpJob, renameFtp, setTitleUpdateActive, syncAuroraArtwork, uploadBrowserFiles, uploadFtp, uploadIso,
  deleteInstalledContent, discoverAuroraRoot, getAuroraCover, getDrives, loadAuroraLibrary, loadAuroraTitleUpdates, moveInstalledContent, moveXboxGame,
  type AuroraGame, type AuroraLibrary, type AuroraTitleUpdate,
  type ContentItem, type InstalledContentIndex, type ContentManifest, type FtpEntry, type FtpJob, type IsoInfo, type SaveEntry, type SaveProfile,
  type ServerConfig,
} from './api'
import { ArtworkDialog } from './artwork'
import { useI18n } from './i18n'
import { rememberAuroraRoot, resolveAuroraRoot, storedAuroraRoot } from './aurora-root'

function errorText(error: unknown): string { return error instanceof Error ? error.message : 'Unknown error' }
// Coarse on purpose: the point is "is this current", not an exact duration.
function relativeAge(seconds: number): string {
  if (seconds < 60) return `${Math.max(0, Math.round(seconds))}s`
  if (seconds < 3600) return `${Math.round(seconds / 60)}m`
  if (seconds < 86400) return `${Math.round(seconds / 3600)}h`
  return `${Math.round(seconds / 86400)}d`
}
function joinPath(path: string, name: string): string { return `${path.replace(/\/+$/, '')}/${name}`.replace(/\/+/g, '/') }
function validXboxDestination(value: string): boolean { return /^\/[A-Za-z0-9]+\/.+/.test(value) && !value.includes('\\') && value.split('/').every(part => part !== '.' && part !== '..') }
function bytes(value?: number): string {
  if (!value) return '—'
  const units = ['B', 'KB', 'MB', 'GB']; let n = value; let unit = 0
  while (n >= 1024 && unit < units.length - 1) { n /= 1024; unit += 1 }
  return `${n.toFixed(unit ? 1 : 0)} ${units[unit]}`
}

let activeCoverReads = 0
const waitingCoverReads: Array<() => void> = []
async function withCoverReadSlot<T>(work: () => Promise<T>): Promise<T> {
  if (activeCoverReads >= 3) await new Promise<void>(resolve => waitingCoverReads.push(resolve))
  activeCoverReads += 1
  try { return await work() }
  finally { activeCoverReads -= 1; waitingCoverReads.shift()?.() }
}

function LibraryCover({ xboxIp, root, game }: { xboxIp: string; root: string; game: AuroraGame }) {
  const element = useRef<HTMLSpanElement>(null)
  const [cover, setCover] = useState<string | null>(null)
  useEffect(() => {
    if (!root) return
    setCover(null)
    let active = true
    let started = false
    const load = () => {
      if (started) return
      started = true
      void withCoverReadSlot(() => active ? getAuroraCover(xboxIp, root, game) : Promise.resolve(null)).then(image => { if (active) setCover(image) }).catch(() => {})
    }
    if (!('IntersectionObserver' in window)) load()
    else {
      const observer = new IntersectionObserver(items => { if (items.some(item => item.isIntersecting)) { observer.disconnect(); load() } }, { rootMargin: '200px' })
      if (element.current) observer.observe(element.current)
      return () => { active = false; observer.disconnect() }
    }
    return () => { active = false }
  }, [xboxIp, root, game])
  return <span ref={element} className="game-cover-placeholder" aria-hidden="true">{cover ? <img src={cover} alt="" /> : game.name.slice(0, 1).toUpperCase()}</span>
}

export function XboxLibrary({ xboxIp, onOpenContent, onOpenSaves }: { xboxIp: string; onOpenContent: (game: AuroraGame) => void; onOpenSaves: (game: AuroraGame) => void }) {
  const { t } = useI18n()
  // The Aurora folder is set in one place, Configuration. This page only reads it.
  const [root, setRoot] = useState(storedAuroraRoot)
  const [games, setGames] = useState<AuroraGame[]>([])
  const [drives, setDrives] = useState<string[]>([])
  const [search, setSearch] = useState('')
  const [sortBy, setSortBy] = useState<'name' | 'recent' | 'played'>('name')
  const [favoritesOnly, setFavoritesOnly] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [targetByGame, setTargetByGame] = useState<Record<number, string>>({})
  const [moving, setMoving] = useState<number | null>(null)
  const [artworkGame, setArtworkGame] = useState<AuroraGame | null>(null)
  const [syncingArtwork, setSyncingArtwork] = useState(false)
  const [expandedContentId, setExpandedContentId] = useState<number | null>(null)
  const [libraryAge, setLibraryAge] = useState<AuroraLibrary | null>(null)

  const load = useCallback(async (requestedRoot = root, opts: { force?: boolean } = {}) => {
    if (!xboxIp) return
    setBusy(true); setError(''); setNotice('')
    try {
      let selectedRoot = requestedRoot.trim()
      // Nothing configured yet: find it on the console once and save it as
      // the configured folder, so Configuration shows what was found.
      const discovered = !selectedRoot
      if (discovered) selectedRoot = await discoverAuroraRoot(xboxIp)
      // The drive list is a separate FTP call and contends with any running
      // transfer. It is decoration next to the library itself, so let it fail
      // quietly and keep whatever list we already had.
      const [library, availableDrives] = await Promise.all([
        loadAuroraLibrary(xboxIp, selectedRoot, opts.force ? 0 : 90),
        getDrives(xboxIp).catch(() => null),
      ])
      if (opts.force && library.games.length) {
        // Re-confirm what is installed for every title too, so the DLC and
        // updates panels are current and not just the game list. Queued
        // server-side, so this returns immediately even mid-transfer.
        // Group by the drive each game actually lives on; content sits beside
        // the game, so refreshing against the wrong drive would find nothing.
        const byDrive = new Map<string, string[]>()
        for (const game of library.games) {
          if (!/^[0-9A-F]{8}$/i.test(game.titleId)) continue
          const target = game.sourceDrive ? `${game.sourceDrive.replace(/:$/, '')}:` : 'Hdd1:'
          const existing = byDrive.get(target) || []
          if (!existing.includes(game.titleId)) existing.push(game.titleId)
          byDrive.set(target, existing)
        }
        let queuedTotal = 0
        for (const [target, titleIds] of byDrive) {
          const queued = await refreshInstalledContent(xboxIp, target, titleIds).catch(() => null)
          queuedTotal += queued?.queued || 0
        }
        if (queuedTotal) setNotice(t('indexRefreshQueued', { count: queuedTotal }))
      }
      setRoot(selectedRoot); setGames(library.games)
      if (availableDrives) setDrives(availableDrives)
      setLibraryAge(library.stale || library.source === 'cache' ? library : null)
      if (discovered) rememberAuroraRoot(selectedRoot)
    } catch (cause) { setError(errorText(cause)) }
    finally { setBusy(false) }
  }, [root, xboxIp])
  useEffect(() => {
    if (!xboxIp) return
    void (async () => {
      // The configured folder wins over this browser's copy, so a change made
      // in Configuration anywhere is picked up here.
      const start = await resolveAuroraRoot().catch(() => '') || root
      if (start) setRoot(start)
      await load(start || '')
    })()
  }, [xboxIp]) // Load when this page first opens or when the console changes.

  const filtered = games.filter(game => (!favoritesOnly || game.isFavorite) && `${game.name} ${game.titleId} ${game.publisher}`.toLocaleLowerCase().includes(search.trim().toLocaleLowerCase())).sort((a, b) => sortBy === 'recent' ? (b.lastPlayed || '').localeCompare(a.lastPlayed || '') || a.name.localeCompare(b.name) : sortBy === 'played' ? b.timesPlayed - a.timesPlayed || a.name.localeCompare(b.name) : a.name.localeCompare(b.name))
  async function move(game: AuroraGame) {
    const target = targetByGame[game.contentId]
    if (!target) return
    setMoving(game.contentId); setError(''); setNotice('')
    try { await moveXboxGame(xboxIp, game, target); setNotice(t('moveQueued', { game: game.name, drive: target })); setTargetByGame(current => ({ ...current, [game.contentId]: '' })) }
    catch (cause) { setError(errorText(cause)) }
    finally { setMoving(null) }
  }
  async function syncAllArtwork() {
    const unique = new Map(games.filter(game => /^[0-9A-F]{8}$/i.test(game.titleId)).map(game => [game.titleId.toUpperCase(), { title_id: game.titleId.toUpperCase(), name: game.name }]))
    if (!unique.size) return
    setSyncingArtwork(true); setError(''); setNotice('')
    try {
      const titles = [...unique.values()]
      for (let index = 0; index < titles.length; index += 200) await syncAuroraArtwork(xboxIp, root, titles.slice(index, index + 200))
      setNotice(t('artworkBulkQueued', { count: titles.length }))
    } catch (cause) { setError(errorText(cause)) }
    finally { setSyncingArtwork(false) }
  }

  return <div className="page-content tool-page">
    <div className="page-intro"><span className="eyebrow">XBOX / AURORA</span><h1>{t('xboxLibraryTitle')}</h1><p>{t('xboxLibraryDescription')}</p></div>
    {!xboxIp ? <div className="empty-state panel-message"><p>{t('xboxRequired')}</p></div> : <>
      <section className="tool-panel library-controls"><span className="compact-field grow library-root" title={t('auroraRootFromSettings')}><span>{t('auroraRoot')}</span><strong>{root || '—'}</strong></span><button className="button primary" disabled={busy} onClick={() => void load()}>{busy ? t('loadingLibrary') : t('refreshLibrary')}</button><button className="button secondary" disabled={busy} onClick={() => void load(root, { force: true })}>{t('recheckConsole')}</button><button className="button secondary" disabled={busy || syncingArtwork || !games.length || !root} onClick={() => void syncAllArtwork()}>{syncingArtwork ? t('syncingArtwork') : t('syncLibraryArtwork')}</button><label className="search-field library-search"><span aria-hidden="true">⌕</span><input value={search} onChange={event => setSearch(event.target.value)} placeholder={t('searchGames')} aria-label={t('searchGames')} /></label><label className="compact-field library-sort"><span>{t('sortBy')}</span><select value={sortBy} onChange={event => setSortBy(event.target.value as 'name' | 'recent' | 'played')}><option value="name">{t('sortName')}</option><option value="recent">{t('sortRecent')}</option><option value="played">{t('sortMostPlayed')}</option></select></label><label className="check-field library-favorites"><input type="checkbox" checked={favoritesOnly} onChange={event => setFavoritesOnly(event.target.checked)} />{t('favoritesOnly')}</label><span className="result-count">{t('manyTitles', { count: filtered.length })}</span></section>
      {error && <p className="inline-error">{error}</p>}{notice && <p className="connection-message success">{notice}</p>}
      {libraryAge && <p className="connection-message">{libraryAge.busy ? t('libraryCachedBusy', { age: relativeAge(libraryAge.ageSeconds) }) : t('libraryCached', { age: relativeAge(libraryAge.ageSeconds) })}</p>}
      <section className="tool-panel library-list"><div className="library-list-head"><span>{t('game')}</span><span>{t('titleId')}</span><span>{t('drive')}</span><span>{t('move')}</span><span>{t('manage')}</span></div>
        {busy && games.length === 0 && <div className="empty-table">{t('loadingLibrary')}</div>}
        {!busy && !error && filtered.length === 0 && <div className="empty-table">{games.length ? t('noSearchMatches') : t('noAuroraGames')}</div>}
        {filtered.map(game => <Fragment key={game.contentId}>
          <article className="library-game"><div className="library-game-title"><LibraryCover xboxIp={xboxIp} root={root} game={game} /><div><strong>{game.name}{game.isFavorite ? ' ★' : ''}</strong><small>{[game.publisher, game.releaseDate, game.discsInSet > 1 ? `Disc ${game.discNum}/${game.discsInSet}` : ''].filter(Boolean).join(' · ')}</small></div></div><code>{game.titleId}</code><span>{game.sourceDrive || '—'}</span><div className="move-controls"><select aria-label={t('move')} value={targetByGame[game.contentId] || ''} disabled={!game.sourceDrive} onChange={event => setTargetByGame(current => ({ ...current, [game.contentId]: event.target.value }))}><option value="">{game.sourceDrive ? t('chooseDrive') : t('driveUnknown')}</option>{drives.filter(drive => drive.replace(/:$/, '') !== game.sourceDrive).map(drive => <option key={drive} value={drive}>{drive.replace(/:$/, '')}</option>)}</select><button className="button secondary" disabled={!targetByGame[game.contentId] || moving === game.contentId} onClick={() => void move(game)}>{moving === game.contentId ? '…' : t('move')}</button></div><div className="library-actions"><button className="button secondary" onClick={() => setArtworkGame(game)}>{t('artwork')}</button><button className="button secondary" aria-expanded={expandedContentId === game.contentId} onClick={() => setExpandedContentId(current => current === game.contentId ? null : game.contentId)}>{t('content')}</button><button className="button secondary" onClick={() => onOpenContent(game)}>{t('openFullPage')}</button><button className="button secondary" onClick={() => onOpenSaves(game)}>{t('saves')}</button></div></article>
          {expandedContentId === game.contentId && <ContentManager embedded xboxIp={xboxIp} drive={game.sourceDrive || drives[0] || 'Hdd1:'} initialTitleId={game.titleId} initialGameName={game.name} auroraRoot={root} />}
        </Fragment>)}
      </section>
      {artworkGame && <ArtworkDialog xboxIp={xboxIp} root={root} game={artworkGame} onClose={() => setArtworkGame(null)} />}
    </>}
  </div>
}

export function FtpManager({ xboxIp }: { xboxIp: string }) {
  const { t } = useI18n()
  const [cwd, setCwd] = useState('/')
  const [entries, setEntries] = useState<FtpEntry[]>([])
  const [jobs, setJobs] = useState<FtpJob[]>([])
  const [selected, setSelected] = useState<string[]>([])
  const [folderName, setFolderName] = useState('')
  const [serverPaths, setServerPaths] = useState('')
  const [uploadMessage, setUploadMessage] = useState('')
  const fileInput = useRef<HTMLInputElement>(null)
  const folderInput = useRef<HTMLInputElement>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [downloading, setDownloading] = useState<string | null>(null)
  const [downloadProgress, setDownloadProgress] = useState<number | null>(null)
  const cwdRef = useRef(cwd)

  const load = useCallback(async (path?: string) => {
    if (!xboxIp) return
    const targetPath = path ?? cwdRef.current
    setBusy(true); setError('')
    try {
      const data = await listFtp(xboxIp, targetPath)
      setEntries(data.entries.sort((a, b) => a.type === b.type ? a.name.localeCompare(b.name) : a.type === 'dir' ? -1 : 1))
      cwdRef.current = data.cwd; setCwd(data.cwd); setSelected([])
    } catch (cause) { setEntries([]); setError(errorText(cause)) }
    finally { setBusy(false) }
  }, [xboxIp])
  const loadJobs = useCallback(async () => { try { setJobs(await getFtpJobs()) } catch { /* Main panel shows API errors. */ } }, [])
  useEffect(() => { void load('/'); void loadJobs(); const id = window.setInterval(() => void loadJobs(), 2500); return () => clearInterval(id) }, [load, loadJobs])
  useEffect(() => { folderInput.current?.setAttribute('webkitdirectory', '') }, [])

  async function perform(action: () => Promise<void>, reload = true) {
    setBusy(true); setError('')
    try { await action(); if (reload) await load() }
    catch (cause) { setError(errorText(cause)) }
    finally { setBusy(false) }
  }
  function toggle(name: string) { setSelected(values => values.includes(name) ? values.filter(value => value !== name) : [...values, name]) }
  function navigate(entry: FtpEntry) { if (entry.type === 'dir') void load(joinPath(cwdRef.current, entry.name)) }
  function saveBrowserDownload(blob: Blob, name: string) {
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url; link.download = name
    document.body.append(link); link.click(); link.remove()
    window.setTimeout(() => URL.revokeObjectURL(url), 60000)
  }
  async function download(entry: FtpEntry) {
    setDownloading(entry.name); setDownloadProgress(null); setError('')
    try {
      const blob = await downloadBrowserFile(xboxIp, joinPath(cwdRef.current, entry.name), setDownloadProgress)
      saveBrowserDownload(blob, entry.name)
    } catch (cause) { setError(errorText(cause)) }
    finally { setDownloading(null); setDownloadProgress(null) }
  }
  async function downloadArchive(names: string[]) {
    setDownloading('archive'); setDownloadProgress(null); setError('')
    try {
      const blob = await downloadBrowserArchive(xboxIp, names.map(name => joinPath(cwdRef.current, name)))
      saveBrowserDownload(blob, names.length === 1 ? `${names[0]}.zip` : 'Xbox-files.zip')
    } catch (cause) { setError(errorText(cause)) }
    finally { setDownloading(null) }
  }
  function uploadLocalFiles(input: HTMLInputElement) {
    const files = Array.from(input.files || [])
    if (!files.length) return
    setBusy(true); setError(''); setUploadMessage(t('uploadingFiles', { count: files.length }))
    void uploadBrowserFiles(xboxIp, cwdRef.current, files).then(() => {
      setUploadMessage(t('localUploadComplete', { count: files.length }))
      return load()
    }).catch(cause => setError(errorText(cause))).finally(() => { setBusy(false); input.value = '' })
  }
  const breadcrumbs = cwd.split('/').filter(Boolean)

  return <div className="page-content tool-page">
    <div className="page-intro"><span className="eyebrow">XBOX / FTP</span><h1>{t('ftpManagerTitle')}</h1><p>{t('ftpManagerDescription')}</p></div>
    {!xboxIp ? <div className="empty-state panel-message"><p>{t('xboxRequired')}</p></div> : <>
      <section className="tool-panel ftp-browser">
        <div className="tool-toolbar"><div className="breadcrumbs"><button onClick={() => void load('/')}>/</button>{breadcrumbs.map((part, index) => <button key={`${part}-${index}`} onClick={() => void load(`/${breadcrumbs.slice(0, index + 1).join('/')}`)}>/{part}</button>)}</div><button className="button secondary" disabled={busy} onClick={() => void load()}>{t('refresh')}</button></div>
        <div className="tool-actions"><label className="compact-field"><span>{t('folderName')}</span><input value={folderName} onChange={event => setFolderName(event.target.value)} /></label><button className="button secondary" disabled={!folderName.trim() || busy} onClick={() => void perform(async () => { await mkdirFtp(xboxIp, joinPath(cwd, folderName.trim())); setFolderName('') })}>{t('newFolder')}</button><label className="compact-field grow"><span>{t('serverPaths')}</span><input value={serverPaths} onChange={event => setServerPaths(event.target.value)} placeholder="/srv/godsend/Transfer/game.iso" /></label><button className="button secondary" disabled={!serverPaths.trim() || busy} onClick={() => void perform(async () => { await uploadFtp(xboxIp, serverPaths.split('\n').map(path => path.trim()).filter(Boolean), cwd); setServerPaths('') }, false)}>{t('upload')}</button><input ref={fileInput} className="visually-hidden" type="file" multiple onChange={event => { const files = Array.from(event.target.files || []); if (!files.length) return; setBusy(true); setError(''); setUploadMessage(t('uploadingFiles', { count: files.length })); void uploadBrowserFiles(xboxIp, cwd, files).then(() => { setUploadMessage(t('localUploadComplete', { count: files.length })); return load() }).catch(cause => setError(errorText(cause))).finally(() => { setBusy(false); event.target.value = '' }) }} /><input ref={folderInput} className="visually-hidden" type="file" multiple onChange={event => uploadLocalFiles(event.currentTarget)} /><button className="button secondary" disabled={busy} onClick={() => folderInput.current?.click()}>{t('chooseLocalFolder')}</button><button className="button primary" disabled={busy} onClick={() => fileInput.current?.click()}>{t('chooseLocalFiles')}</button></div>
        <p className="tool-hint">{t('serverPathsHint')}</p>
        {uploadMessage && <p className="connection-message success">{uploadMessage}</p>}
        {error && <p className="inline-error">{error}</p>}
        {selected.length > 0 && <div className="selection-bar"><span>{t('selectedItems', { count: selected.length })}</span><button className="text-button" disabled={downloading !== null} onClick={() => void downloadArchive(selected)}>{downloading === 'archive' ? t('preparingArchive') : t('downloadZip')}</button><button className="text-button" onClick={() => void perform(async () => { for (const name of selected) await deleteFtp(xboxIp, joinPath(cwd, name)) })}>{t('delete')}</button><button className="text-button" onClick={() => { const target = window.prompt(t('move')); if (target) void perform(async () => { for (const name of selected) await renameFtp(xboxIp, joinPath(cwd, name), joinPath(target, name)) }) }}>{t('move')}</button><button className="text-button" onClick={() => { const target = window.prompt(t('copy')); if (target) void perform(async () => { for (const name of selected) { const entry = entries.find(item => item.name === name); await copyFtp(xboxIp, joinPath(cwd, name), joinPath(target, name), entry?.type === 'dir') } }, false) }}>{t('copy')}</button></div>}
        <div className="file-table" role="table"><div className="file-row file-head" role="row"><span /><span>{t('name')}</span><span>{t('type')}</span><span>{t('size')}</span></div>{entries.map(entry => <div className="file-row" role="row" key={entry.name}><input type="checkbox" checked={selected.includes(entry.name)} onChange={() => toggle(entry.name)} aria-label={entry.name} /><div className="file-cell"><button className={entry.type === 'dir' ? 'file-name dir' : 'file-name'} onClick={() => navigate(entry)}>{entry.type === 'dir' ? '▸' : '·'} {entry.name}</button><button className="file-download" disabled={downloading !== null} title={entry.type === 'dir' ? t('downloadZip') : t('downloadToDevice')} aria-label={entry.type === 'dir' ? t('downloadFolder', { name: entry.name }) : t('downloadFile', { name: entry.name })} onClick={() => void (entry.type === 'dir' ? downloadArchive([entry.name]) : download(entry))}>{downloading === entry.name || (downloading === 'archive' && selected.length === 1 && selected[0] === entry.name) ? downloadProgress === null ? '…' : `${Math.round(downloadProgress * 100)}%` : '↓'}</button></div><span>{t(entry.type === 'dir' ? 'folder' : 'file')}</span><span>{bytes(entry.size)}</span></div>)}{!busy && entries.length === 0 && <div className="empty-table">{t('emptyDirectory')}</div>}</div>
      </section>
      <section className="tool-panel transfer-panel"><div className="section-heading"><div><span className="eyebrow">FTP</span><h2>{t('ftpTransfers')}</h2></div></div>{jobs.length === 0 ? <div className="empty-table">{t('noFtpTransfers')}</div> : jobs.map(job => <div className="transfer-row" key={job.id}><span className={`status-dot ${job.state === 'Ready' ? 'ready' : job.state === 'Error' ? 'error' : 'processing'}`} /><strong>{job.name}</strong><span>{job.state}{job.progress !== undefined ? ` · ${job.progress}%` : ''}</span>{['Ready', 'Error'].includes(job.state) && <button className="text-button" onClick={() => void removeFtpJob(job.id).then(loadJobs)}>{t('remove')}</button>}</div>)}</section>
    </>}
  </div>
}

const contentSourceLabels: Record<string, string> = { minerva: 'Minerva', ia: 'Internet Archive', xboxunity: 'Xbox Unity' }
function contentSourceLabel(source: string): string { return contentSourceLabels[source.toLowerCase()] || source }

function ContentRows({ items, title, note, drives, busy, onQueue, onToggle, onDelete, onMove }: { items: ContentItem[]; title: string; note?: string; drives: string[]; busy: boolean; onQueue: (item: ContentItem) => void; onToggle?: (item: ContentItem) => void; onDelete: (item: ContentItem) => void; onMove: (item: ContentItem, drive: string) => void }) {
  const { t } = useI18n()
  const [targetByItem, setTargetByItem] = useState<Record<string, string>>({})
  return <section className="tool-panel content-panel"><div className="section-heading"><div><span className="eyebrow">CONTENT</span><h2>{title}</h2>{note && <small>{note}</small>}</div></div>{items.length === 0 ? <div className="empty-table">{t('noContent')}</div> : items.map(item => {
    const key = `${item.content_type}-${item.file_name}-${item.source}`
    const sourceDrive = item.drive?.replace(/:$/, '')
    return <div className="content-row" key={key}><div><strong title={item.file_name && item.file_name !== item.display_name ? item.file_name : undefined}>{item.display_name}</strong>{item.description && item.description !== item.display_name && <small>{item.description}</small>}<small>{contentSourceLabel(item.source)}{item.version ? ` · v${item.version}` : ''}{item.size ? ` · ${bytes(item.size)}` : ''}{sourceDrive ? ` · ${sourceDrive}` : ''}</small></div><div className="content-actions">{item.installed && <span className="tag">{t('installed')}</span>}{item.active && <span className="tag ready-tag">{t('active')}</span>}{item.aurora_cached !== undefined && <span className="tag">{t(item.aurora_cached ? 'auroraCached' : 'auroraNotCached')}</span>}{item.aurora_only ? null : item.installed ? <>{onToggle && <button className="button secondary" disabled={busy} onClick={() => onToggle(item)}>{t(item.active ? 'deactivate' : 'activate')}</button>}<select aria-label={t('targetDriveFor', { name: item.display_name })} value={targetByItem[key] || ''} disabled={busy} onChange={event => setTargetByItem(current => ({ ...current, [key]: event.target.value }))}><option value="">{t('chooseDrive')}</option>{drives.filter(drive => drive.replace(/:$/, '').toLowerCase() !== sourceDrive?.toLowerCase()).map(drive => <option key={drive} value={drive}>{drive}</option>)}</select><button className="button secondary" disabled={busy || !targetByItem[key]} onClick={() => onMove(item, targetByItem[key])}>{t('move')}</button><button className="text-button destructive" disabled={busy} onClick={() => onDelete(item)}>{t('delete')}</button></> : <button className="button primary" disabled={busy} onClick={() => onQueue(item)}>{t('install')}</button>}</div></div>
  })}</section>
}

/** Aurora's size strings ("232.9 MB", "1.3 GB") back to an approximate byte count. */
function auroraSizeBytes(text: string): number {
  const match = /^\s*([\d.]+)\s*(B|KB|MB|GB)\s*$/i.exec(text)
  if (!match) return 0
  const power = ['B', 'KB', 'MB', 'GB'].indexOf(match[2].toUpperCase())
  return Number(match[1]) * 1024 ** power
}

/**
 * Fold Aurora's list of known updates into the installed ones.
 *
 * The file in 000B0000 is matched to Aurora's active entry by file name and
 * size (every Minecraft update is called tu00000001_00000000, so the name
 * alone says nothing), which gives it its real version number. Every other
 * update Aurora knows about is listed after it, marked as Aurora-only.
 */
function mergeAuroraTitleUpdates(installed: ContentItem[], known: AuroraTitleUpdate[]): ContentItem[] {
  if (!known.length) return installed
  const used = new Set<number>()
  const sameFile = (item: ContentItem, row: AuroraTitleUpdate) => {
    if (row.fileName.toLowerCase() !== item.file_name.toLowerCase()) return false
    const approx = auroraSizeBytes(row.sizeText)
    return !item.size || !approx || Math.abs(item.size - approx) <= Math.max(approx * 0.1, 1024 * 1024)
  }
  const merged = installed.map(item => {
    if (!/^000b0000$/i.test(item.content_type)) return item
    const row = known.find(candidate => !used.has(candidate.id) && candidate.active && sameFile(item, candidate)) || known.find(candidate => !used.has(candidate.id) && sameFile(item, candidate))
    if (!row) return item
    used.add(row.id)
    return { ...item, display_name: row.displayName || item.display_name, version: row.version || item.version, aurora_cached: row.cached }
  })
  const rest = known.filter(row => !used.has(row.id)).map((row): ContentItem => ({
    title_id: row.titleId, content_type: '000B0000', display_name: row.displayName || `Title Update ${row.version}`, file_name: row.fileName,
    version: row.version, source: 'Aurora', installed: false, active: row.active, aurora_cached: row.cached, aurora_only: true,
  }))
  return [...merged, ...rest]
}

/**
 * Game name with suggestions from the console's Aurora library.
 *
 * Typing any part of a name (or a title ID) lists matching games; picking one
 * fills in the title ID and drive, so nobody has to know that Minecraft is
 * 584111F7. The library comes from the server's shared copy of Aurora's
 * database, so this costs no FTP.
 */
function GameNameField({ xboxIp, value, onChange, onPick }: { xboxIp: string; value: string; onChange: (value: string) => void; onPick: (game: AuroraGame) => void }) {
  const { t } = useI18n()
  const [games, setGames] = useState<AuroraGame[]>([])
  const [open, setOpen] = useState(false)
  const [highlight, setHighlight] = useState(0)
  useEffect(() => {
    if (!xboxIp) return
    let active = true
    void (async () => {
      const root = await resolveAuroraRoot().catch(() => '')
      if (!root) return
      const library = await loadAuroraLibrary(xboxIp, root, 24 * 60 * 60).catch(() => null)
      if (!active || !library) return
      // One entry per title: multi-disc games appear once per disc in Aurora.
      const unique = new Map<string, AuroraGame>()
      for (const game of library.games) if (/^[0-9A-F]{8}$/i.test(game.titleId) && !unique.has(game.titleId.toUpperCase())) unique.set(game.titleId.toUpperCase(), game)
      setGames([...unique.values()].sort((a, b) => a.name.localeCompare(b.name)))
    })()
    return () => { active = false }
  }, [xboxIp])
  const query = value.trim().toLocaleLowerCase()
  const matches = query ? games.filter(game => game.name.toLocaleLowerCase().includes(query) || game.titleId.toLowerCase().startsWith(query))
    .sort((a, b) => Number(!a.name.toLocaleLowerCase().startsWith(query)) - Number(!b.name.toLocaleLowerCase().startsWith(query)) || a.name.localeCompare(b.name)).slice(0, 8) : []
  const showList = open && matches.length > 0
  function pick(game: AuroraGame) { setOpen(false); onPick(game) }
  return <label className="field game-name-field"><span>{t('gameName')}</span>
    <input value={value} role="combobox" aria-expanded={showList} aria-autocomplete="list" aria-controls="game-name-options" autoComplete="off" placeholder={games.length ? t('gameNameSearch') : undefined}
      onChange={event => { onChange(event.target.value); setOpen(true); setHighlight(0) }}
      onFocus={() => setOpen(true)} onBlur={() => setTimeout(() => setOpen(false), 120)}
      onKeyDown={event => {
        if (!showList) return
        if (event.key === 'ArrowDown') { event.preventDefault(); setHighlight(index => (index + 1) % matches.length) }
        else if (event.key === 'ArrowUp') { event.preventDefault(); setHighlight(index => (index - 1 + matches.length) % matches.length) }
        else if (event.key === 'Enter') { event.preventDefault(); pick(matches[Math.min(highlight, matches.length - 1)]) }
        else if (event.key === 'Escape') setOpen(false)
      }} />
    {showList && <ul className="game-suggestions" id="game-name-options" role="listbox">{matches.map((game, index) => <li key={game.titleId} role="option" aria-selected={index === highlight} className={index === highlight ? 'active' : undefined} onMouseDown={event => { event.preventDefault(); pick(game) }} onMouseEnter={() => setHighlight(index)}><strong>{game.name}</strong><small>{game.titleId.toUpperCase()}{game.sourceDrive ? ` · ${game.sourceDrive}` : ''}</small></li>)}</ul>}
  </label>
}

export function ContentManager({ xboxIp, drive, initialTitleId = '', initialGameName = '', embedded = false, auroraRoot = '' }: { xboxIp: string; drive: string; initialTitleId?: string; initialGameName?: string; embedded?: boolean; auroraRoot?: string }) {
  const { t } = useI18n(); const [titleId, setTitleId] = useState(initialTitleId); const [gameName, setGameName] = useState(initialGameName)
  const [manifest, setManifest] = useState<ContentManifest | null>(null); const [sourceFilter, setSourceFilter] = useState('all'); const [tus, setTus] = useState<ContentItem[]>([]); const [drives, setDrives] = useState<string[]>([]); const [error, setError] = useState(''); const [notice, setNotice] = useState(''); const [busy, setBusy] = useState(false)
  const [selectedDrive, setSelectedDrive] = useState(drive)
  const [index, setIndex] = useState<InstalledContentIndex | null>(null)
  useEffect(() => { if (xboxIp) void getDrives(xboxIp).then(setDrives).catch(() => setDrives([])) }, [xboxIp])
  useEffect(() => { setSelectedDrive(drive) }, [drive])
  useEffect(() => { if (embedded && initialTitleId) void load() }, [embedded, initialTitleId, xboxIp])
  // While a rescan is queued or running, poll so the panel updates itself
  // once the console frees up, instead of showing stale data until someone
  // clicks refresh again.
  useEffect(() => {
    if (!index?.queued && !index?.scanning) return
    const timer = setTimeout(() => { void load() }, 8000)
    return () => clearTimeout(timer)
  }, [index?.queued, index?.scanning, index?.scanned_at])
  // Installed items come from the server's index and available ones from the
  // catalog, so this panel no longer competes with a running transfer for the
  // console's single FTP slot.
  async function load(opts: { refresh?: boolean; id?: string; name?: string; drive?: string } = {}) {
    const id = (opts.id ?? titleId).trim().toUpperCase()
    const name = (opts.name ?? gameName).trim()
    const targetDrive = opts.drive ?? selectedDrive
    if (!id) return
    setBusy(true); setError('')
    try {
      const [discovered, updates, known] = await Promise.all([
        discoverXboxContent(xboxIp, targetDrive, id, name, { refresh: opts.refresh }),
        getTitleUpdates(id, name).catch(() => [] as ContentItem[]),
        // Every update Aurora has a copy of, from the server's shared copy of
        // its database. Re-checking the console re-reads that too.
        (async () => {
          const root = auroraRoot || await resolveAuroraRoot().catch(() => '')
          return root ? loadAuroraTitleUpdates(xboxIp, root, id, opts.refresh ? 0 : undefined).catch(() => [] as AuroraTitleUpdate[]) : []
        })(),
      ])
      setManifest(discovered.manifest); setIndex(discovered.index)
      const installed = mergeAuroraTitleUpdates(discovered.manifest.title_updates || [], known)
      const seen = new Set(installed.map(item => `${item.file_name}:${item.source}`))
      setTus([...installed, ...updates.filter(item => !seen.has(`${item.file_name}:${item.source}`))])
    } catch (cause) { setError(errorText(cause)) }
    finally { setBusy(false) }
  }
  async function queue(item: ContentItem) { setBusy(true); setError(''); try { await queueContent(item, gameName.trim() || manifest?.game_name?.trim() || titleId.trim().toUpperCase(), xboxIp, selectedDrive) } catch (cause) { setError(errorText(cause)) } finally { setBusy(false) } }
  async function toggle(item: ContentItem) { setBusy(true); setError(''); try { await setTitleUpdateActive(item, xboxIp, item.drive || selectedDrive, !item.active); await load() } catch (cause) { setError(errorText(cause)) } finally { setBusy(false) } }
  async function deleteItem(item: ContentItem) { if (!window.confirm(t('confirmDeleteContent', { name: item.display_name }))) return; setBusy(true); setError(''); setNotice(''); try { await deleteInstalledContent(item, xboxIp, selectedDrive); setNotice(t('contentDeleted', { name: item.display_name })); await load() } catch (cause) { setError(errorText(cause)) } finally { setBusy(false) } }
  async function moveItem(item: ContentItem, target: string) { setBusy(true); setError(''); setNotice(''); try { await moveInstalledContent(item, xboxIp, selectedDrive, target); setNotice(t('contentMoved', { name: item.display_name, drive: target })); await load() } catch (cause) { setError(errorText(cause)) } finally { setBusy(false) } }
  return <div className={embedded ? 'inline-content' : 'page-content tool-page'}>
    {!embedded && <div className="page-intro"><span className="eyebrow">XBOX / CONTENT</span><h1>{t('contentTitle')}</h1><p>{t('contentDescription')}</p></div>}
    {!xboxIp ? <div className="empty-state panel-message"><p>{t('xboxRequired')}</p></div> : <>
      {embedded && <div className="inline-content-head"><div><span className="eyebrow">{t('content')}</span><strong>{gameName || titleId}</strong></div><button className="button secondary" disabled={busy} onClick={() => void load()}>{busy ? '…' : t('refresh')}</button><button className="button secondary" disabled={busy || index?.scanning} onClick={() => void load({ refresh: true })}>{t('recheckConsole')}</button></div>}
      {index && <p className="connection-message">{index.scanning ? t('indexScanning') : index.queued ? t('indexQueued') : index.known ? t('indexConfirmed', { age: relativeAge(index.age_seconds) }) : t('indexUnknown')}</p>}
      {!embedded && <section className="tool-panel query-panel"><div className="settings-form"><GameNameField xboxIp={xboxIp} value={gameName} onChange={setGameName} onPick={game => { const pickedDrive = game.sourceDrive ? `${game.sourceDrive.replace(/:$/, '')}:` : selectedDrive; setGameName(game.name); setTitleId(game.titleId.toUpperCase()); setSelectedDrive(pickedDrive); setManifest(null); setTus([]); void load({ id: game.titleId, name: game.name, drive: pickedDrive }) }} /><label className="field"><span>{t('titleId')}</span><input value={titleId} onChange={event => setTitleId(event.target.value.toUpperCase())} placeholder="4D5307E6" /></label><label className="field"><span>{t('drive')}</span><select value={selectedDrive} onChange={event => { setSelectedDrive(event.target.value); setManifest(null); setTus([]) }}>{[...new Set([selectedDrive, ...drives])].map(item => <option key={item} value={item}>{item}</option>)}</select></label><button className="button primary" disabled={!titleId.trim() || busy} onClick={() => void load()}>{t('loadContent')}</button><button className="button secondary" disabled={!titleId.trim() || busy || index?.scanning} onClick={() => void load({ refresh: true })}>{t('recheckConsole')}</button></div>{error && <p className="inline-error">{error}</p>}{notice && <p className="connection-message success">{notice}</p>}</section>}
      {embedded && error && <p className="inline-error">{error}</p>}{embedded && notice && <p className="connection-message success">{notice}</p>}
      {busy && !manifest && <div className="empty-table">{t('loadingContent')}</div>}
      {manifest && (() => {
        const downloadable = (item: ContentItem) => !item.installed && !item.aurora_only && Boolean(item.source)
        const sources = [...new Set([...(manifest.dlcs || []), ...tus].filter(downloadable).map(item => item.source))].sort()
        const active = sources.includes(sourceFilter) ? sourceFilter : 'all'
        const shown = (items: ContentItem[]) => active === 'all' ? items : items.filter(item => !downloadable(item) || item.source === active)
        return <>
          {sources.length > 1 && <label className="field content-source-filter"><span>{t('contentSource')}</span><select value={active} onChange={event => setSourceFilter(event.target.value)}><option value="all">{t('allSources')}</option>{sources.map(source => <option key={source} value={source}>{contentSourceLabel(source)}</option>)}</select></label>}
          <div className={embedded ? 'inline-content-panels' : 'stacked-panels'}><ContentRows title={t('availableDlc')} items={shown(manifest.dlcs || [])} drives={drives} busy={busy} onQueue={item => void queue(item)} onDelete={item => void deleteItem(item)} onMove={(item, target) => void moveItem(item, target)} /><ContentRows title={t('titleUpdates')} note={tus.some(item => item.aurora_cached !== undefined) ? t('auroraTuNote') : undefined} items={shown(tus)} drives={drives} busy={busy} onQueue={item => void queue(item)} onToggle={item => void toggle(item)} onDelete={item => void deleteItem(item)} onMove={(item, target) => void moveItem(item, target)} /></div>
        </>
      })()}
    </>}
  </div>
}

export function SaveManager({ xboxIp, drive, initialTitleId = '', initialGameName = '' }: { xboxIp: string; drive: string; initialTitleId?: string; initialGameName?: string }) {
  const { t } = useI18n(); const [titleId, setTitleId] = useState(initialTitleId); const [gameName, setGameName] = useState(initialGameName); const [profiles, setProfiles] = useState<SaveProfile[]>([]); const [profile, setProfile] = useState<SaveProfile | null>(null); const [entries, setEntries] = useState<SaveEntry[]>([]); const [busy, setBusy] = useState(false); const [error, setError] = useState(''); const [targetProfile, setTargetProfile] = useState(''); const [useKeyVault, setUseKeyVault] = useState(false)
  async function discover(id = titleId) { if (!id.trim()) return; setBusy(true); setError(''); try { const next = await discoverSaves(xboxIp, drive, id.trim().toUpperCase()); setProfiles(next); setProfile(null); setEntries([]) } catch (cause) { setError(errorText(cause)) } finally { setBusy(false) } }
  async function select(next: SaveProfile) { if (!titleId.trim()) return; setBusy(true); setError(''); try { setProfile(next); setEntries(await listSaves(xboxIp, drive, titleId.trim(), next.profile_id)) } catch (cause) { setError(errorText(cause)) } finally { setBusy(false) } }
  async function action(work: () => Promise<void>) { setBusy(true); setError(''); try { await work() } catch (cause) { setError(errorText(cause)) } finally { setBusy(false) } }
  return <div className="page-content tool-page"><div className="page-intro"><span className="eyebrow">XBOX / SAVES</span><h1>{t('savesTitle')}</h1><p>{t('savesDescription')}</p></div>{!xboxIp ? <div className="empty-state panel-message"><p>{t('xboxRequired')}</p></div> : <><section className="tool-panel query-panel"><div className="settings-form"><GameNameField xboxIp={xboxIp} value={gameName} onChange={setGameName} onPick={game => { const id = game.titleId.toUpperCase(); setGameName(game.name); setTitleId(id); setProfiles([]); setProfile(null); setEntries([]); void discover(id) }} /><label className="field"><span>{t('titleId')}</span><input value={titleId} onChange={event => setTitleId(event.target.value.toUpperCase())} placeholder="4D5307E6" /></label><button className="button primary" disabled={busy || !titleId.trim()} onClick={() => void discover()}>{t('discoverProfiles')}</button><button className="button secondary" disabled={busy} onClick={() => void action(() => backupAllSaves(xboxIp, drive))}>{t('backUpAll')}</button></div>{error && <p className="inline-error">{error}</p>}</section><div className="two-panel"><section className="tool-panel"><div className="section-heading"><div><span className="eyebrow">XBOX</span><h2>{t('profile')}</h2></div></div>{profiles.map(item => <button className={profile?.profile_id === item.profile_id ? 'profile-row selected' : 'profile-row'} key={item.profile_id} onClick={() => void select(item)}><strong>{item.profile_name || item.profile_id}</strong><small>{item.profile_id}{item.save_count !== undefined ? ` · ${item.save_count}` : ''}</small></button>)}</section><section className="tool-panel"><div className="section-heading"><div><span className="eyebrow">XBOX</span><h2>{t('saveFiles')}</h2></div>{profile && <button className="button secondary" disabled={busy} onClick={() => void action(() => downloadSave(xboxIp, drive, titleId, profile.profile_id, ''))}>{t('backUp')}</button>}</div>{!profile ? <div className="empty-table">{t('selectProfile')}</div> : entries.map(entry => <div className="save-row" key={entry.name}><strong>{entry.name}</strong><span>{bytes(entry.size)}</span></div>)}{profile && <div className="save-copy-controls"><label className="field"><span>{t('copyToProfile')}</span><select value={targetProfile} onChange={event => setTargetProfile(event.target.value)}><option value="">{t('chooseProfile')}</option>{profiles.filter(item => item.profile_id !== profile.profile_id).map(item => <option key={item.profile_id} value={item.profile_id}>{item.profile_name || item.profile_id}</option>)}</select></label><label className="check-field"><input type="checkbox" checked={useKeyVault} onChange={event => setUseKeyVault(event.target.checked)} />{t('useKeyVault')}</label><button className="button secondary" disabled={busy || !targetProfile || !entries.length} onClick={() => void action(() => copySave(xboxIp, drive, titleId, profile.profile_id, targetProfile, useKeyVault))}>{t('copy')}</button></div>}{profile && <button className="text-button destructive" disabled={busy} onClick={() => { if (window.confirm(t('delete'))) void action(() => deleteSave(xboxIp, drive, titleId, profile.profile_id).then(() => discover())) }}>{t('delete')}</button>}</section></div></>}</div>
}

export function IsoTools({ xboxIp, serverConfig }: { xboxIp: string; serverConfig: ServerConfig }) {
  const defaultDrive = serverConfig.default_drive || 'Hdd1:'
  const { t } = useI18n(); const [isoPath, setIsoPath] = useState(''); const [outDir, setOutDir] = useState(''); const [info, setInfo] = useState<IsoInfo | null>(null); const [result, setResult] = useState(''); const [error, setError] = useState(''); const [busy, setBusy] = useState(false); const [progress, setProgress] = useState<number | null>(null)
  const [sendAfterConversion, setSendAfterConversion] = useState(false)
  const [xboxDestination, setXboxDestination] = useState('')
  async function probe() { setBusy(true); setError(''); setResult(''); try { setInfo(await probeIso(isoPath.trim())) } catch (cause) { setError(errorText(cause)) } finally { setBusy(false) } }
  async function convert(format: 'god' | 'xex') {
    setBusy(true); setError(''); setResult('')
    try {
      const data = await convertIso(format, isoPath.trim(), outDir.trim())
      setResult(t('conversionComplete', { path: data.outputDir }))
      if (sendAfterConversion) {
        const configuredPath = format === 'god' ? serverConfig.custom_god_path || 'GOD' : serverConfig.custom_xex_path || 'Games'
        const automaticDestination = `/${defaultDrive.replace(/:$/, '')}/${configuredPath.replace(/\\/g, '/').replace(/^\/+|\/+$/g, '')}`
        const destination = xboxDestination.trim() || automaticDestination
        await uploadFtp(xboxIp, [data.outputDir], destination)
        setResult(t('conversionAndTransferQueued', { path: data.outputDir }))
      }
    } catch (cause) { setError(errorText(cause)) } finally { setBusy(false) }
  }
  async function selectLocalIso(file: File) {
    setBusy(true); setError(''); setResult(''); setProgress(0); setInfo(null)
    try {
      const paths = await getServerPaths()
      const files = await uploadIso(file, setProgress)
      if (!files[0]?.name) throw new Error('The server did not return the uploaded ISO name.')
      const separator = paths.transfer_dir.includes('\\') ? '\\' : '/'
      setIsoPath(`${paths.transfer_dir.replace(/[\\/]$/, '')}${separator}${files[0].name}`)
      setOutDir(current => current || paths.ready_dir)
      setResult(t('isoReadyForTools', { name: files[0].name }))
    } catch (cause) { setError(errorText(cause)) }
    finally { setBusy(false); setProgress(null) }
  }
  const canConvert = Boolean(isoPath.trim() && outDir.trim() && !busy && (!sendAfterConversion || (xboxIp && (!xboxDestination.trim() || validXboxDestination(xboxDestination.trim())))))
  return <div className="page-content tool-page"><div className="page-intro"><span className="eyebrow">SERVER / ISO</span><h1>{t('isoToolsTitle')}</h1><p>{t('isoToolsDescription')}</p></div><section className="tool-panel"><div className="iso-picker"><label className="button secondary"><input className="visually-hidden" type="file" accept=".iso" disabled={busy} onChange={event => { const file = event.target.files?.[0]; event.target.value = ''; if (file) void selectLocalIso(file) }} />{t('chooseIsoFiles')}</label>{progress !== null && <><progress value={progress} max={1} aria-label={t('uploadingIso', { percent: Math.round(progress * 100) })} /><span>{t('uploadingIso', { percent: Math.round(progress * 100) })}</span></>}</div><div className="settings-form iso-form"><label className="field"><span>{t('isoPath')}</span><input value={isoPath} onChange={event => setIsoPath(event.target.value)} placeholder="/srv/godsend/Transfer/game.iso" /></label><label className="field"><span>{t('outputDirectory')}</span><input value={outDir} onChange={event => setOutDir(event.target.value)} placeholder="/srv/godsend/Ready" /></label><label className="check-field iso-auto-ftp"><input type="checkbox" checked={sendAfterConversion} disabled={!xboxIp || busy} onChange={event => setSendAfterConversion(event.target.checked)} />{t('sendAfterConversion')}</label>{sendAfterConversion && <label className="field iso-ftp-destination"><span>{t('xboxTransferFolder')}</span><input value={xboxDestination} disabled={busy} onChange={event => setXboxDestination(event.target.value)} placeholder={`/${defaultDrive.replace(/:$/, '')}/Games`} /><small>{t('xboxTransferFolderHint')}</small></label>}<button className="button secondary" disabled={!isoPath.trim() || busy} onClick={() => void probe()}>{t('probe')}</button><button className="button primary" disabled={!canConvert} onClick={() => void convert('god')}>{t('convertToGod')}</button><button className="button primary" disabled={!canConvert} onClick={() => void convert('xex')}>{t('extractToXex')}</button></div>{error && <p className="inline-error">{error}</p>}{result && <p className="connection-message success">{result}</p>}{info && <div className="disc-info"><span className="eyebrow">{t('discInfo')}</span><strong>{info.displayName}</strong><span>{t('titleId')}: {info.titleId} · Media ID: {info.mediaId}</span><small>{t('disc', { number: info.discNumber, count: info.discCount })}{info.isOriginalXbox ? ' · Original Xbox' : ''}</small></div>}</section></div>
}
