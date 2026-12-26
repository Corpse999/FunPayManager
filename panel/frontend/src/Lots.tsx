import {useCallback, useEffect, useMemo, useRef, useState} from 'react'
import {api, errMsg} from './api'
import {useApp} from './ctx'
import {Confirm, Empty, Field, Modal, SettingRow, TextArea} from './ui'
import type {AutoRaise, Lot, LotForm} from './types'

type FieldValue = string | boolean | string[]

const sameValue = (a: FieldValue, b: FieldValue): boolean =>
  Array.isArray(a) && Array.isArray(b) ? a.length === b.length && a.every((x, i) => x === b[i]) : a === b

const asStr = (v: FieldValue | undefined): string => (typeof v === 'string' ? v : '')

function LotEditor(props: {
  accountId: string
  lotId: number
  nodeId: number
  onClose: () => void
  onSaved: () => void
  onDelete?: () => void
}) {
  const app = useApp()
  const [form, setForm] = useState<LotForm | null>(null)
  const [values, setValues] = useState<Record<string, FieldValue>>({})
  const [initial, setInitial] = useState<Record<string, FieldValue>>({})
  const [loadError, setLoadError] = useState('')
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({})
  const [message, setMessage] = useState('')
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    let alive = true
    const p = props.lotId > 0 ? api.getLotForm(props.accountId, props.lotId) : api.getNewLotForm(props.accountId, props.nodeId)
    p.then(f => {
      if (!alive) return
      setForm(f)
      const v: Record<string, FieldValue> = {}
      for (const fl of f.fields) {
        if (fl.type === 'hidden' || fl.name in v) continue // при повторе имени нода работает с первым полем
        v[fl.name] = fl.type === 'checkbox' ? fl.checked : fl.multiple ? [...fl.values] : fl.value
      }
      setValues(v)
      setInitial(v)
    }).catch(e => alive && setLoadError(errMsg(e)))
    return () => {
      alive = false
    }
  }, [props.accountId, props.lotId, props.nodeId])

  async function save() {
    if (!form) return
    setBusy(true)
    setMessage('')
    setFieldErrors({})
    // Отправляем только изменённое вместе с исходными значениями: остальное на сайте могло поменяться,
    // пока форма открыта (например, проданные ключи автовыдачи).
    const changed: Record<string, FieldValue> = {}
    const base: Record<string, FieldValue> = {}
    for (const k of Object.keys(values)) {
      if (sameValue(values[k], initial[k])) continue
      changed[k] = values[k]
      base[k] = initial[k]
    }
    try {
      const r = await api.saveLot(props.accountId, form.lot_id, form.node_id, changed, base)
      if (r.ok) {
        app.toast('success', 'Лот сохранён')
        props.onSaved()
      } else {
        setFieldErrors(r.field_errors ?? {})
        setMessage(r.message || (Object.keys(r.field_errors ?? {}).length ? 'Исправьте ошибки в полях' : 'Сайт отклонил сохранение'))
      }
    } catch (e) {
      setMessage(errMsg(e))
    } finally {
      setBusy(false)
    }
  }

  const set = (name: string, v: FieldValue) => setValues(p => ({...p, [name]: v}))

  return (
    <Modal title={props.lotId > 0 ? `Лот #${props.lotId}` : `Новый лот (категория ${props.nodeId})`} onClose={props.onClose} wide>
      {loadError && <div className="error-box">{loadError}</div>}
      {!form && !loadError && <div className="muted">Загрузка формы…</div>}
      {form && (
        <div className="form-grid">
          {form.fields.filter(f => f.type !== 'hidden').map(f => {
            const err = fieldErrors[f.name]
            const label = f.label || f.name
            const v = asStr(values[f.name])
            const lbl = f.required ? label + ' *' : label
            switch (f.type) {
              case 'textarea':
                return <Field key={f.name} label={lbl} error={err}><TextArea rows={5} aria-label={lbl} value={v} onChange={e => set(f.name, e.target.value)} /></Field>
              case 'select':
                if (f.multiple) {
                  const sel = Array.isArray(values[f.name]) ? (values[f.name] as string[]) : []
                  return (
                    <Field key={f.name} label={lbl} error={err} hint="Ctrl+клик — выбрать несколько">
                      <select multiple size={Math.min(8, Math.max(3, f.options.length))} value={sel}
                        onChange={e => set(f.name, Array.from(e.target.selectedOptions, o => o.value))}>
                        {f.options.map(o => <option key={o.value} value={o.value}>{o.label || o.value}</option>)}
                      </select>
                    </Field>
                  )
                }
                return (
                  <Field key={f.name} label={lbl} error={err}>
                    <select value={v} onChange={e => set(f.name, e.target.value)}>
                      {f.options.map(o => <option key={o.value} value={o.value}>{o.label || o.value}</option>)}
                    </select>
                  </Field>
                )
              case 'checkbox':
                return (
                  <div key={f.name} className={'field' + (err ? ' has-error' : '')}>
                    <label className="check">
                      <input type="checkbox" checked={values[f.name] === true} onChange={e => set(f.name, e.target.checked)} /> {lbl}
                    </label>
                    {err && <span className="field-error">{err}</span>}
                  </div>
                )
              case 'radio':
                return (
                  <div key={f.name} className={'field' + (err ? ' has-error' : '')}>
                    <span className="field-label">{lbl}</span>
                    <div className="radio-group">
                      {f.options.map(o => (
                        <label key={o.value} className="check">
                          <input type="radio" name={'f_' + f.name} checked={v === o.value} onChange={() => set(f.name, o.value)} /> {o.label || o.value}
                        </label>
                      ))}
                    </div>
                    {err && <span className="field-error">{err}</span>}
                  </div>
                )
              default:
                return <Field key={f.name} label={lbl} error={err}><input value={v} onChange={e => set(f.name, e.target.value)} /></Field>
            }
          })}
          {message && <div className="error-box">{message}</div>}
          <div className="actions">
            {props.onDelete && <button className="btn danger push-left" onClick={props.onDelete}>Удалить лот</button>}
            <button className="btn" onClick={props.onClose}>Отмена</button>
            <button className="btn primary" disabled={busy} onClick={save}>{busy ? 'Сохранение…' : 'Сохранить'}</button>
          </div>
        </div>
      )}
    </Modal>
  )
}

// «сегодня в 18:40», «завтра в 02:15», «25 декабря в 18:40»
function fmtWhen(ms: number): string {
  const d = new Date(ms)
  const day = (shift: number) => {
    const x = new Date()
    x.setDate(x.getDate() + shift)
    return x.toDateString()
  }
  const name = d.toDateString() === day(0) ? 'сегодня' : d.toDateString() === day(1) ? 'завтра' : d.toDateString() === day(-1) ? 'вчера'
    : d.toLocaleDateString('ru-RU', {day: 'numeric', month: 'long'})
  return `${name} в ${d.toLocaleTimeString('ru-RU', {hour: '2-digit', minute: '2-digit'})}`
}

const RAISE_REFRESH = 10_000

function AutoRaiseRow(props: {accountId: string; online: boolean}) {
  const app = useApp()
  const {accountId} = props
  const [st, setSt] = useState<AutoRaise | null>(null)
  const [busy, setBusy] = useState(false)
  const seq = useRef(0) // ответ, запрошенный до переключения, не должен вернуть тумблер назад

  const load = useCallback(() => {
    const n = seq.current
    api.autoRaise(accountId).then(v => { if (n === seq.current) setSt(v) }).catch(() => { /* сервер недоступен: об этом уже сказано в списке лотов */ })
  }, [accountId])

  useEffect(() => {
    load()
    return () => { seq.current++ }
  }, [load, props.online])

  const enabled = st?.enabled ?? false
  const poll = !busy && (enabled || st === null) // состояние ещё не получено: сервер мог быть недоступен
  useEffect(() => {
    if (!poll) return
    const t = window.setInterval(load, RAISE_REFRESH)
    return () => window.clearInterval(t)
  }, [poll, load])

  async function toggle(on: boolean) {
    const n = ++seq.current
    setBusy(true)
    try {
      const v = await api.setAutoRaise(accountId, on)
      if (n === seq.current) setSt(v)
      else { // пока шёл ответ, состояние перечитали: оно могло быть ещё прежним
        seq.current++
        load()
      }
    } catch (e) {
      app.toast('error', errMsg(e))
    } finally {
      setBusy(false)
    }
  }

  let hint = 'Поднимает все активные лоты, кроме валюты, как только FunPay разрешит. Работает на сервере, панель можно закрыть.'
  if (st && !st.supported) hint = 'Эта версия ноды не умеет поднимать лоты сама. Обновите ноду в разделе «Серверы».'
  else if (st?.enabled) {
    const last = st.raised_at > 0 ? ` Последнее: ${fmtWhen(st.raised_at)}.` : ''
    if (!props.online) hint = 'Продолжится, когда аккаунт подключится к FunPay.' + last
    else if (st.checked_at === 0 && !st.error) hint = 'Читаем список лотов…'
    else if (st.games === 0 && !st.error) hint = 'Нет активных лотов, которые можно поднять.'
    else hint = (st.next_at > Date.now() ? `Следующая попытка: ${fmtWhen(st.next_at)}.` : 'Поднимаем лоты…') + last
  }
  return (
    <div className="set-group auto-raise">
      <SettingRow as="label" title="Автоподнятие" hint={<>
        {hint}
        {st?.enabled && st.error && <span className="danger-text raise-error">{st.error}</span>}
      </>}>
        <input type="checkbox" role="switch" className="switch" checked={enabled} disabled={busy || !st?.supported} onChange={e => toggle(e.target.checked)} />
      </SettingRow>
    </div>
  )
}

export function LotsView() {
  const app = useApp()
  const acc = app.accountId
  const [lots, setLots] = useState<Lot[] | null>(null)
  const [error, setError] = useState('')
  const [q, setQ] = useState('')
  const [filter, setFilter] = useState<'all' | 'active' | 'inactive'>('all')
  const [editor, setEditor] = useState<{lotId: number; nodeId: number} | null>(null)
  const [deleting, setDeleting] = useState<number | null>(null)
  const [newNode, setNewNode] = useState('')
  const [busy, setBusy] = useState(false)

  const load = useCallback(async () => {
    if (!acc) return
    setError('')
    try {
      setLots(await api.getLots(acc))
    } catch (e) {
      setLots([])
      setError(errMsg(e))
    }
  }, [acc])

  useEffect(() => {
    setLots(null)
    load()
  }, [load])

  const groups = useMemo(() => {
    const needle = q.trim().toLowerCase()
    const m = new Map<string, {nodeId: number; lots: Lot[]}>()
    for (const l of lots ?? []) {
      if (filter === 'active' && !l.active) continue
      if (filter === 'inactive' && l.active) continue
      if (needle && !(l.title.toLowerCase().includes(needle) || l.category.toLowerCase().includes(needle) || String(l.id) === needle)) continue
      const key = l.category || 'Без категории'
      const g = m.get(key) ?? {nodeId: l.node_id, lots: []}
      g.lots.push(l)
      m.set(key, g)
    }
    return [...m.entries()]
  }, [lots, q, filter])

  async function raise(nodeId: number) {
    try {
      const r = await api.raiseLots(acc, nodeId)
      const min = Math.ceil(r.wait / 60)
      app.toast(r.ok ? 'success' : 'info', r.message + (min > 0 ? (r.ok ? ` (снова через ${min} мин)` : ` (подождите ${min} мин)`) : ''))
    } catch (e) {
      app.toast('error', errMsg(e))
    }
  }

  async function remove() {
    if (deleting == null) return
    setBusy(true)
    try {
      await api.deleteLot(acc, deleting)
      app.toast('success', 'Лот удалён')
      setDeleting(null)
      setEditor(null)
      load()
    } catch (e) {
      app.toast('error', errMsg(e))
      setDeleting(null)
    } finally {
      setBusy(false)
    }
  }

  function createNew() {
    const n = Number(newNode.trim())
    if (!Number.isInteger(n) || n <= 0) return app.toast('error', 'Введите числовой ID категории (node), например 1234')
    setEditor({lotId: 0, nodeId: n})
  }

  if (!acc) return <div className="page"><Empty>Добавьте аккаунт на вкладке «Аккаунты».</Empty></div>

  return (
    <div className="page">
      <div className="page-head">
        <h2>Лоты</h2>
        <form className="toolbar" onSubmit={e => { e.preventDefault(); createNew() }}>
          <input className="node-input" aria-label="ID категории (node) для нового лота" placeholder="ID категории (node)" value={newNode} onChange={e => setNewNode(e.target.value)} />
          <button className="btn primary" type="submit">Создать лот</button>
        </form>
      </div>
      <AutoRaiseRow key={acc} accountId={acc} online={app.statuses[acc]?.state === 'online'} />
      <div className="filter-bar">
        <input className="search" aria-label="Поиск лотов" placeholder="Поиск по названию, категории или ID" value={q} onChange={e => setQ(e.target.value)} />
        <select aria-label="Фильтр по статусу" value={filter} onChange={e => setFilter(e.target.value as typeof filter)}>
          <option value="all">Все</option>
          <option value="active">Активные</option>
          <option value="inactive">Неактивные</option>
        </select>
        <button className="btn" onClick={load}>Обновить</button>
      </div>
      {error && <div className="error-box">{error}</div>}
      {lots === null && !error && <Empty>Загрузка…</Empty>}
      {lots !== null && groups.length === 0 && !error && <Empty>Лотов не найдено.</Empty>}
      {groups.map(([cat, g]) => (
        <section key={cat} className="surface lot-group">
          <div className="surface-head">
            <h3>{cat} <span className="muted count">{g.lots.length}</span></h3>
            {g.nodeId > 0 && <button className="btn sm" onClick={() => raise(g.nodeId)}>Поднять</button>}
          </div>
          <div className="table-scroll">
          <table className="table lots-table">
            <thead><tr><th>ID</th><th>Описание</th><th>Сервер</th><th className="num">Кол-во</th><th className="num">Цена</th><th>Статус</th><th /></tr></thead>
            <tbody>
              {g.lots.map(l => (
                <tr key={l.id} className={l.active ? '' : 'inactive'}>
                  <td className="muted">{l.id}</td>
                  <td className="wrap lot-title">{l.title}</td>
                  <td>{l.server || '—'}</td>
                  <td className="num">{l.amount || '—'}</td>
                  <td className="num nowrap">{l.price_text || l.price}</td>
                  <td>
                    <span className={'pill ' + (l.active ? 'ok' : '')}>{l.active ? 'Активен' : 'Неактивен'}</span>
                    {l.auto_delivery && <div className="muted small">автовыдача</div>}
                  </td>
                  <td className="row-actions">
                    <button className="btn sm" onClick={() => setEditor({lotId: l.id, nodeId: l.node_id})}>Изменить</button>
                    <button className="btn sm danger" onClick={() => setDeleting(l.id)}>Удалить</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          </div>
        </section>
      ))}
      {editor && (
        <LotEditor
          accountId={acc}
          lotId={editor.lotId}
          nodeId={editor.nodeId}
          onClose={() => setEditor(null)}
          onSaved={() => {
            setEditor(null)
            load()
          }}
          onDelete={editor.lotId > 0 ? () => setDeleting(editor.lotId) : undefined}
        />
      )}
      {deleting != null && (
        <Confirm title="Удалить лот?" text={`Лот #${deleting} будет удалён на FunPay. Это действие нельзя отменить.`} busy={busy} onOk={remove} onCancel={() => setDeleting(null)} />
      )}
    </div>
  )
}
