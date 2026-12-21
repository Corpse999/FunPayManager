import {useCallback, useEffect, useState} from 'react'
import {api, errMsg} from './api'
import {useApp} from './ctx'
import {Confirm, Empty} from './ui'
import type {LogEntry} from './types'

const LEVEL: Record<string, string> = {info: 'Инфо', warn: 'Предупр.', error: 'Ошибка'}
const LEVEL_PILL: Record<string, string> = {warn: 'warn', error: 'bad'}

export function LogView() {
  const app = useApp()
  const [rows, setRows] = useState<LogEntry[] | null>(null)
  const [error, setError] = useState('')
  const [server, setServer] = useState('')
  const [clearing, setClearing] = useState(false)
  const [busy, setBusy] = useState(false)

  const load = useCallback(async () => {
    try {
      setRows(await api.recentLogs(500))
      setError('')
    } catch (e) {
      setError(errMsg(e))
    }
  }, [])

  useEffect(() => {
    load()
  }, [load])

  const clear = async () => {
    setBusy(true)
    let failed = ''
    try {
      await api.clearLogs(server)
    } catch (e) {
      failed = errMsg(e)
    }
    // Перечитываем в любом случае: при частичной ошибке часть серверов уже очищена.
    await load()
    if (failed) setError(failed)
    setBusy(false)
    setClearing(false)
  }

  const shown = rows && server ? rows.filter(r => r.server_id === server) : rows
  // Аккаунт ищется на том же сервере, что прислал запись: нода не может подписать запись чужим аккаунтом.
  const name = (r: LogEntry) => app.accounts.find(a => a.id === r.account_id && a.server_id === r.server_id)?.name ?? ''

  return (
    <div className="page">
      <div className="page-head">
        <h2>Журнал</h2>
        <div className="toolbar">
          {app.servers.length > 1 && (
            <select value={server} onChange={e => setServer(e.target.value)} aria-label="Фильтр по серверу">
              <option value="">Все серверы</option>
              {app.servers.map(s => <option key={s.id} value={s.id}>{s.name}</option>)}
            </select>
          )}
          <button className="btn" onClick={load}>Обновить</button>
          <button className="btn danger" disabled={!rows} onClick={() => setClearing(true)}>Очистить</button>
        </div>
      </div>
      {error && <div className="error-box">{error}</div>}
      {shown && shown.length === 0 && <Empty>Записей пока нет.</Empty>}
      {shown && shown.length > 0 && (
        <div className="surface table-scroll">
        <table className="table log">
          <thead>
            <tr><th>Время</th><th>Уровень</th><th>Сервер</th><th>Источник</th><th>Аккаунт</th><th className="log-msg">Сообщение</th></tr>
          </thead>
          <tbody>
            {shown.map(r => (
              <tr key={`${r.server_id}:${r.id}`} className={'lvl-' + r.level}>
                <td className="nowrap">{new Date(r.ts).toLocaleString('ru-RU')}</td>
                <td><span className={'pill ' + (LEVEL_PILL[r.level] ?? '')}>{LEVEL[r.level] ?? r.level}</span></td>
                <td>{r.server_name}</td>
                <td>{r.source}</td>
                <td>{name(r)}</td>
                <td className="log-msg wrap">{r.message}</td>
              </tr>
            ))}
          </tbody>
        </table>
        </div>
      )}
      {clearing && (
        <Confirm
          title="Очистить журнал?"
          text={server
            ? `Все записи журнала сервера «${app.servers.find(s => s.id === server)?.name ?? ''}» будут удалены.`
            : 'Все записи журнала будут удалены на всех подключённых серверах.'}
          okLabel="Очистить"
          busy={busy}
          onOk={clear}
          onCancel={() => setClearing(false)}
        />
      )}
    </div>
  )
}
