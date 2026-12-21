import {useEffect, useState, type ReactNode} from 'react'
import {EventsOn} from '../wailsjs/runtime/runtime'
import {api, errMsg} from './api'
import {useApp} from './ctx'
import {SettingRow} from './ui'
import type {UpdateInfo, UpdateProgress} from './types'

// Состояние живёт на уровне модуля, пока открыто приложение:
// - результат проверки: повторный заход в настройки не дёргает GitHub (у API без токена лимит 60 запросов в час);
// - установка: загрузка идёт в Go и не прерывается, если уйти с вкладки, а при возврате карточка снова её показывает.
const CACHE_MS = 30 * 60 * 1000
let cached: {info: UpdateInfo; at: number} | null = null

type InstallState = {running: boolean; progress: UpdateProgress | null; error: string}
let install: InstallState = {running: false, progress: null, error: ''}
const listeners = new Set<(s: InstallState) => void>()
function setInstall(patch: Partial<InstallState>) {
  install = {...install, ...patch}
  listeners.forEach(l => l(install))
}

const fmtDate = (iso: string) => {
  const d = new Date(iso)
  return isNaN(d.getTime()) ? '' : d.toLocaleDateString('ru-RU', {day: 'numeric', month: 'long', year: 'numeric'})
}
const fmtMB = (n: number) => (n / 1024 / 1024).toLocaleString('ru-RU', {maximumFractionDigits: 1})

function sinceText(at: number) {
  const min = Math.floor((Date.now() - at) / 60000)
  return min < 1 ? 'только что' : `${min} мин назад`
}

async function runInstall(onDone: (ok: boolean) => void) {
  setInstall({running: true, progress: null, error: ''})
  const off = EventsOn('update:progress', (p: UpdateProgress) => setInstall({progress: p}))
  try {
    const restarting = await api.installUpdate()
    onDone(restarting)
    // при перезапуске оставляем «Установка…»: окно сейчас закроется
    if (!restarting) setInstall({running: false, progress: null})
  } catch (e) {
    // после ошибки статус мог измениться (например, exe уже заменён, но перезапуск не удался);
    // кеш обновляется до setInstall, и слушатели получают его вместе с ошибкой
    const i = await api.checkUpdate().catch(() => null)
    if (i) cached = {info: i, at: Date.now()}
    setInstall({running: false, progress: null, error: errMsg(e)})
    onDone(false)
  } finally {
    off()
  }
}

export function UpdateCard() {
  const app = useApp()
  const [version, setVersion] = useState(cached?.info.current ?? '')
  const [info, setInfo] = useState<UpdateInfo | null>(cached?.info ?? null)
  const [checkedAt, setCheckedAt] = useState(cached?.at ?? 0)
  const [checking, setChecking] = useState(false)
  const [checkError, setCheckError] = useState('')
  const [inst, setInst] = useState(install)

  async function check() {
    setChecking(true)
    setCheckError('')
    setInstall({error: ''})
    try {
      const i = await api.checkUpdate()
      cached = {info: i, at: Date.now()}
      setInfo(i)
      setCheckedAt(cached.at)
    } catch (e) {
      setCheckError(errMsg(e))
    } finally {
      setChecking(false)
    }
  }

  useEffect(() => {
    // смена состояния установки приносит и свежий результат проверки из кеша
    const sync = (st: InstallState) => {
      setInst(st)
      if (cached) {
        setInfo(cached.info)
        setCheckedAt(cached.at)
      }
    }
    listeners.add(sync)
    setInst(install)
    api.appVersion().then(setVersion).catch(() => {})
    if (!install.running && (!cached || Date.now() - cached.at > CACHE_MS)) check()
    return () => {
      listeners.delete(sync)
    }
  }, [])

  function startInstall() {
    if (install.running) return
    runInstall(restarting => {
      if (restarting) app.toast('success', 'Обновление установлено, приложение перезапускается…')
    })
  }

  const dev = version !== '' && !/^\d/.test(version)
  const p = inst.progress
  const pct = p && p.total > 0 ? Math.min(100, Math.round((p.done / p.total) * 100)) : null
  const error = inst.error || checkError

  let status: {cls: string; text: string} | null = null
  if (info?.installed) status = {cls: 'warn', text: 'Нужен перезапуск'}
  else if (info?.hasUpdate) status = {cls: 'warn', text: 'Есть обновление'}
  else if (info && !dev) status = {cls: 'ok', text: 'Актуальная'}

  let latest: ReactNode = checking ? 'Проверка…' : '—'
  if (info?.latest) {
    latest = (
      <>
        {info.latest}
        {info.publishedAt && <span className="muted"> от {fmtDate(info.publishedAt)}</span>}
      </>
    )
  }

  let note: string | null = null
  if (info?.installed) note = info.reason
  else if (dev) note = 'Сборка из исходников не обновляется автоматически. Готовую версию можно скачать с GitHub.'
  else if (info?.hasUpdate && !info.canInstall && !inst.running) note = info.reason

  const showInstall = info?.hasUpdate && info.canInstall && !info.installed
  const showPage = (info?.hasUpdate && !info.installed) || dev
  const showCheck = !inst.running && !info?.installed
  const showPanel = inst.running || error !== '' || showInstall || showPage || showCheck

  return (
    <>
      <SettingRow title="Установленная версия" hint={note ?? undefined}>
        <span className="set-value">
          {status && <span className={`pill ${status.cls}`}>{status.text}</span>}
          {dev ? 'Сборка из исходников' : version || '—'}
        </span>
      </SettingRow>
      <SettingRow title="Последняя версия">
        <span className="set-value">{latest}</span>
      </SettingRow>

      {showPanel && (
        <div className="set-panel update-panel">
          {inst.running && (
            <div className="update-progress" role="status">
              <div className="update-bar"><div style={{width: `${pct ?? 0}%`}} /></div>
              <span className="hint">
                {pct === 100 ? 'Установка…' : p ? `Загрузка ${fmtMB(p.done)} из ${fmtMB(p.total)} МБ` : 'Подтвердите установку…'}
              </span>
            </div>
          )}

          {error && <div className="error-box">{error}</div>}

          <div className="set-panel-actions">
            {showInstall && (
              <button className="btn primary" onClick={startInstall} disabled={inst.running}>
                {inst.running ? 'Обновление…' : `Обновить до ${info!.latest}`}
              </button>
            )}
            {showPage && (
              <button className="btn" onClick={() => api.openReleasePage()} disabled={inst.running}>
                {showInstall ? 'Что нового' : 'Скачать с GitHub'}
              </button>
            )}
            {showCheck && (
              <button className="btn" onClick={check} disabled={checking}>
                {checking ? 'Проверка…' : 'Проверить обновления'}
              </button>
            )}
            {showCheck && info && checkedAt > 0 && (
              <span className="update-checked">Проверено {sinceText(checkedAt)}</span>
            )}
          </div>
        </div>
      )}
    </>
  )
}
