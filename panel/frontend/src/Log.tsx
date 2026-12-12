import {useCallback, useEffect, useState} from 'react'
import {api, errMsg} from './api'
import {useApp} from './ctx'
import {Empty} from './ui'
import type {LogEntry} from './types'

const LEVEL: Record<string, string> = {info: 'Инфо', warn: 'Предупр.', error: 'Ошибка'}

export function LogView() {
  const app = useApp()
  const [rows, setRows] = useState<LogEntry[] | null>(null)
  const [error, setError] = useState('')
  const [server, setServer] = useState('')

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

  const shown = rows && server ? rows.filter(r => r.server_id === server) : rows
  const name = (id: string) => app.accounts.find(a => a.id === id)?.name ?? ''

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
        </div>
      </div>
      {error && <div className="error-box">{error}</div>}
      {shown && shown.length === 0 && <Empty>Записей пока нет.</Empty>}
      {shown && shown.length > 0 && (
        <table className="table log">
          <thead>
            <tr><th>Время</th><th>Уровень</th><th>Сервер</th><th>Источник</th><th>Аккаунт</th><th>Сообщение</th></tr>
          </thead>
          <tbody>
            {shown.map(r => (
              <tr key={`${r.server_id}:${r.id}`} className={'lvl-' + r.level}>
                <td className="nowrap">{new Date(r.ts).toLocaleString('ru-RU')}</td>
                <td>{LEVEL[r.level] ?? r.level}</td>
                <td>{r.server_name}</td>
                <td>{r.source}</td>
                <td>{name(r.account_id)}</td>
                <td className="wrap">{r.message}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  )
}
