import {useEffect, useState} from 'react'
import {EventsOn} from '../wailsjs/runtime/runtime'
import {api, errMsg} from './api'
import {useApp} from './ctx'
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
  if (info?.installed) status = {cls: 'ok', text: 'Нужен перезапуск'}
  else if (info?.hasUpdate) status = {cls: 'warn', text: 'Есть обновление'}
  else if (info && !dev) status = {cls: 'ok', text: 'Актуальная версия'}

  let body = null
  if (info?.installed) {
    body = <div className="muted small">{info.reason}</div>
  } else if (info?.hasUpdate) {
    body = (
      <div className="update-offer">
        <div>
          Доступна версия <b>{info.latest}</b>
          {info.publishedAt && <span className="muted"> от {fmtDate(info.publishedAt)}</span>}
        </div>
        {inst.running ? (
          <div className="update-progress" role="status">
            <div className="update-bar"><div style={{width: `${pct ?? 0}%`}} /></div>
            <span className="muted small">
              {pct === 100 ? 'Установка…' : p ? `Загрузка ${fmtMB(p.done)} из ${fmtMB(p.total)} МБ` : 'Подтвердите установку…'}
            </span>
          </div>
        ) : (
          !info.canInstall && info.reason && <div className="muted small">{info.reason}</div>
        )}
      </div>
    )
  } else if (info) {
    body = (
      <div className="muted small">
        {dev ? `Последняя опубликованная версия: ${info.latest}. ${info.reason}. ` : 'Установлена последняя версия. '}
        Проверено {sinceText(checkedAt)}
      </div>
    )
  }

  const showInstall = info?.hasUpdate && info.canInstall && !info.installed
  const showPage = (info?.hasUpdate && !info.installed) || dev

  return (
    <div className="update-box">
      <div className="update-head">
        <div>
          <div className="update-title">FunPay Manager</div>
          <div className="muted small">{dev ? 'Сборка из исходников' : version ? `Версия ${version}` : '\u00a0'}</div>
        </div>
        {status && <span className={`pill ${status.cls}`}>{status.text}</span>}
      </div>

      {body}

      {error && <div className="error-box">{error}</div>}

      <div className="update-actions">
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
        {!inst.running && !info?.installed && (
          <button className={showInstall ? 'btn ghost' : 'btn'} onClick={check} disabled={checking}>
            {checking ? 'Проверка…' : 'Проверить обновления'}
          </button>
        )}
      </div>
    </div>
  )
}
