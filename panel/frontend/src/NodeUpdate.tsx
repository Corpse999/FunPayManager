import {useCallback, useEffect, useState} from 'react'
import {api, errMsg} from './api'
import {Modal} from './ui'
import type {NodeUpdateStatus, NodeVersion, ServerInfo} from './types'

const POLL_MS = 3000
const LOST_LONG_MS = 15 * 60 * 1000 // дольше нода при обычном обновлении не молчит

const STEP_TEXT: Record<string, string> = {
  pull: 'Скачивается новая версия. Нода пока работает.',
  backup: 'Нода остановлена, создаётся копия данных.',
  start: 'Новая версия запускается и проверяется.',
  rollback: 'Новая версия не запустилась, возвращается прежняя.',
}

const fmtDate = (d: Date) => (isNaN(d.getTime()) ? '' : d.toLocaleDateString('ru-RU', {day: 'numeric', month: 'long', year: 'numeric'}))
const isActive = (s: NodeUpdateStatus | null) => s?.state === 'waiting' || s?.state === 'running'

function VersionRow(props: {v: NodeVersion; checked: boolean; onPick: () => void}) {
  const {v} = props
  const current = v.relation === 'current'
  return (
    <label className={'version-row' + (current ? ' current' : '')}>
      <input type="radio" name="node-version" checked={props.checked} disabled={current} onChange={props.onPick} />
      <span className="version-name">{v.version}</span>
      {current && <span className="pill">установлена</span>}
      {v.relation === 'newer' && <span className="pill ok">новая</span>}
      {v.prerelease && <span className="pill warn">бета</span>}
      <span className="muted small version-date">{fmtDate(new Date(v.publishedAt))}</span>
    </label>
  )
}

export function NodeUpdateModal(props: {server: ServerInfo; onClose: () => void; onShowInstall: () => void}) {
  const id = props.server.id
  const [status, setStatus] = useState<NodeUpdateStatus | null>(null)
  const [callError, setCallError] = useState('')
  const [lostAt, setLostAt] = useState(0) // с какого момента нода не отвечает; 0 — отвечает
  const [versions, setVersions] = useState<NodeVersion[] | null>(null)
  const [versionsError, setVersionsError] = useState('')
  const [picked, setPicked] = useState('')
  const [starting, setStarting] = useState(false)
  const [startError, setStartError] = useState('')

  const load = useCallback(async () => {
    try {
      setStatus(await api.nodeUpdateStatus(id))
      setCallError('')
      setLostAt(0)
    } catch (e) {
      setCallError(errMsg(e))
      setLostAt(t => t || Date.now())
    }
  }, [id])

  // Обновление идёт на сервере, нода при этом перезапускается: опрашиваем её, пока окно открыто.
  useEffect(() => {
    let stopped = false
    let timer = 0
    const tick = async () => {
      await load()
      if (!stopped) timer = window.setTimeout(tick, POLL_MS)
    }
    tick()
    return () => {
      stopped = true
      window.clearTimeout(timer)
    }
  }, [load])

  const supported = status?.supported === true
  const loadVersions = useCallback(async () => {
    setVersionsError('')
    try {
      const list = await api.nodeVersions(id)
      setVersions(list)
      setPicked(p => (list.some(v => v.version === p && v.relation !== 'current')
        ? p
        : list.find(v => v.relation === 'newer' && !v.prerelease && !v.abovePanel)?.version ?? ''))
    } catch (e) {
      setVersionsError(errMsg(e))
    }
  }, [id])
  // Версия ноды меняется после обновления: отметки «новая» и «установлена» нужно пересчитать.
  const current = status?.current
  useEffect(() => {
    if (supported) loadVersions()
  }, [supported, current, loadVersions])

  async function start() {
    setStarting(true)
    setStartError('')
    try {
      if (await api.updateNode(id, picked)) await load()
    } catch (e) {
      setStartError(errMsg(e))
    } finally {
      setStarting(false)
    }
  }

  const active = isActive(status)
  const choice = versions?.find(v => v.version === picked)
  const when = status && status.updated_at > 0 ? fmtDate(new Date(status.updated_at)) : ''

  let progress = ''
  if (active) {
    if (!lostAt) progress = status!.state === 'waiting' ? 'Запрос передан серверу.' : STEP_TEXT[status!.step] ?? 'Идёт обновление.'
    else if (Date.now() - lostAt < LOST_LONG_MS) progress = 'Нода перезапускается. Обычно это занимает несколько минут.'
    else progress = 'Нода не отвечает больше 15 минут. Зайдите на сервер и посмотрите журнал: journalctl -u funpay-node-update'
  }

  return (
    <Modal title={`Обновить ноду: ${props.server.name}`} onClose={props.onClose}>
      {!status && (callError ? <div className="error-box">{callError}</div> : <p className="muted">Проверка…</p>)}

      {status && !status.supported && (
        <>
          <p>{status.reason}.</p>
          <p>
            Один раз запустите на сервере команду установки с той же конфигурацией. Она обновит ноду до версии панели и поставит помощник,
            после этого версии можно будет менять здесь. Данные ноды, поставленной этой командой, сохранятся.
          </p>
          <p className="muted small">
            Если вы разворачивали ноду вручную из своего docker-compose.yml, команда установки поставит рядом новую, пустую ноду.
            Такую ноду обновляйте вручную: см. раздел «Обновление» в docs/deployment.md.
          </p>
          <div className="actions">
            <button className="btn" onClick={props.onClose}>Закрыть</button>
            <button className="btn primary" onClick={props.onShowInstall}>Показать команду установки</button>
          </div>
        </>
      )}

      {supported && active && (
        <>
          <div role="status">
            <p><b>{status!.from} → {status!.version}</b></p>
            <p>{progress}</p>
          </div>
          <p className="muted small">Окно можно закрыть: обновление идёт на сервере и продолжится без панели.</p>
          <div className="actions"><button className="btn" onClick={props.onClose}>Закрыть</button></div>
        </>
      )}

      {supported && !active && (
        <>
          <p>Установлена версия {status!.current}.</p>
          {status!.state === 'done' && (
            <p className="muted small">
              Последнее обновление: {status!.from} → {status!.version} ({when}). Встроенный автоответчик обновляется отдельно, в разделе «Плагины».
            </p>
          )}
          {status!.state === 'failed' && (
            <div className="error-box">Обновление до {status!.version} не удалось ({when}). {status!.error}</div>
          )}
          {callError && <div className="error-box">{callError}</div>}

          {versionsError ? (
            <div className="error-box">{versionsError}</div>
          ) : versions === null ? (
            <p className="muted">Загружается список версий…</p>
          ) : versions.length === 0 ? (
            <p className="muted">Опубликованных версий, которые можно поставить из панели, пока нет.</p>
          ) : (
            <div className="version-list" role="radiogroup" aria-label="Версия ноды">
              {versions.map(v => <VersionRow key={v.version} v={v} checked={v.version === picked} onPick={() => setPicked(v.version)} />)}
            </div>
          )}
          {choice?.relation === 'older' && (
            <p className="version-note">Эта версия старше установленной: в ней может не быть последних исправлений безопасности.</p>
          )}
          {choice?.abovePanel && (
            <p className="version-note">Эта версия новее панели. Сначала обновите панель, иначе она может не подключиться к ноде.</p>
          )}
          {startError && <div className="error-box">{startError}</div>}
          <div className="actions">
            <button className="btn" onClick={props.onClose}>Закрыть</button>
            {versionsError && <button className="btn" onClick={loadVersions}>Повторить</button>}
            <button className="btn primary" disabled={!choice || starting || callError !== ''} onClick={start}>
              {starting ? 'Подтвердите…' : choice ? `Перейти на ${choice.version}` : 'Выберите версию'}
            </button>
          </div>
        </>
      )}
    </Modal>
  )
}
