import {useCallback, useEffect, useMemo, useRef, useState} from 'react'
import {api, errMsg} from './api'
import {useApp} from './ctx'
import {Confirm, Empty, Field, Modal, TextArea} from './ui'
import type {PluginInfo, SettingView} from './types'

const PERMS: Record<string, string> = {
  events: 'получать события (сообщения, заказы, имена и статусы аккаунтов, уведомления других плагинов)',
  actions: 'отправлять сообщения и публиковать ответы на отзывы от имени любого вашего аккаунта, читать списки чатов и лотов',
  ui: 'показывать свои вкладки и уведомления',
  storage: 'хранить свои данные на сервере',
  net: 'выходить в интернет',
  fs: 'читать и записывать файлы в своей папке data на сервере',
}
const DANGEROUS = new Set(['net', 'fs'])
const DEFAULT_GROUP = 'Основное'
const groupOf = (f: SettingView) => f.group?.trim() || DEFAULT_GROUP

function SettingsModal(props: {serverId: string; plugin: PluginInfo; onClose: () => void; onSaved: () => void}) {
  const app = useApp()
  const [fields, setFields] = useState<SettingView[] | null>(null)
  const [vals, setVals] = useState<Record<string, unknown>>({})
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [page, setPage] = useState(0)
  // Группы в порядке первого появления в manifest; больше одной — показываем вкладками.
  const groups = useMemo(() => {
    const out: string[] = []
    for (const f of fields ?? []) if (!out.includes(groupOf(f))) out.push(groupOf(f))
    return out
  }, [fields])
  const paged = groups.length > 1
  const cur = Math.min(page, Math.max(groups.length - 1, 0))
  const go = (i: number) => setPage(Math.max(0, Math.min(groups.length - 1, i)))

  useEffect(() => {
    api.pluginSettings(props.serverId, props.plugin.id)
      .then(f => {
        setFields(f)
        const v: Record<string, unknown> = {}
        for (const x of f) {
          let cur = x.type === 'secret' ? '' : x.value ?? x.default ?? (x.type === 'bool' ? false : '')
          if (x.type === 'select' && x.options?.length && !x.options.some(o => o.value === String(cur))) cur = x.options[0].value
          v[x.key] = cur
        }
        setVals(v)
      })
      .catch(e => setError(errMsg(e)))
  }, [props.serverId, props.plugin.id])

  async function save() {
    setBusy(true)
    setError('')
    try {
      const out: Record<string, unknown> = {}
      for (const f of fields ?? []) {
        const v = vals[f.key]
        if (f.type === 'secret' && v === '') continue
        if (f.type === 'number') {
          const raw = String(v ?? '').trim()
          const n = Number(raw)
          if (raw !== '' && Number.isFinite(n)) out[f.key] = n
          else if (typeof f.default === 'number') out[f.key] = f.default
          else {
            if (paged) setPage(groups.indexOf(groupOf(f)))
            throw new Error(`Поле «${f.label || f.key}»: введите число`)
          }
        } else out[f.key] = v
      }
      await api.setPluginSettings(props.serverId, props.plugin.id, out)
      app.toast('success', 'Настройки сохранены')
      props.onSaved()
    } catch (e) {
      setError(errMsg(e))
    } finally {
      setBusy(false)
    }
  }

  const set = (k: string, v: unknown) => setVals(p => ({...p, [k]: v}))
  const str = (v: unknown) => (v === undefined || v === null ? '' : String(v))

  const renderField = (f: SettingView) => {
    const label = f.label || f.key
    switch (f.type) {
      case 'bool':
        return (
          <label key={f.key} className="check">
            <input type="checkbox" checked={vals[f.key] === true} onChange={e => set(f.key, e.target.checked)} /> {label}
          </label>
        )
      case 'textarea':
        return <Field key={f.key} label={label}><TextArea rows={4} aria-label={label} value={str(vals[f.key])} onChange={e => set(f.key, e.target.value)} /></Field>
      case 'select':
        return (
          <Field key={f.key} label={label}>
            <select value={str(vals[f.key])} onChange={e => set(f.key, e.target.value)}>
              {(f.options ?? []).map(o => <option key={o.value} value={o.value}>{o.label}</option>)}
            </select>
          </Field>
        )
      case 'number':
        return <Field key={f.key} label={label}><input type="number" value={str(vals[f.key])} onChange={e => set(f.key, e.target.value)} /></Field>
      case 'secret':
        return (
          <Field key={f.key} label={label} hint={f.has_value ? 'Значение сохранено. Оставьте пустым, чтобы не менять.' : undefined}>
            <input type="password" autoComplete="off" value={str(vals[f.key])} onChange={e => set(f.key, e.target.value)} />
          </Field>
        )
      default:
        return <Field key={f.key} label={label}><input value={str(vals[f.key])} onChange={e => set(f.key, e.target.value)} /></Field>
    }
  }

  return (
    <Modal title={`Настройки: ${props.plugin.name}`} onClose={props.onClose} wide={paged}>
      {error && <div className="error-box">{error}</div>}
      {fields === null && !error && <div className="muted">Загрузка…</div>}
      {fields && fields.length === 0 && <Empty>У плагина нет настроек.</Empty>}
      {fields && fields.length > 0 && (
        <>
          <p className="plugin-note">Эти поля задал плагин <b>{props.plugin.id}</b>, он прочитает всё, что вы введёте. Не вводите golden_key, SECRET_KEY и мастер-пароль: плагинам они не нужны.</p>
          {paged ? (
            <div className="psettings">
              <nav className="psettings-nav" role="tablist" aria-orientation="vertical"
                onKeyDown={e => {
                  const d = e.key === 'ArrowDown' || e.key === 'ArrowRight' ? 1 : e.key === 'ArrowUp' || e.key === 'ArrowLeft' ? -1 : 0
                  if (!d) return
                  e.preventDefault()
                  const n = Math.max(0, Math.min(groups.length - 1, cur + d))
                  go(n)
                  ;(e.currentTarget.children[n] as HTMLElement | undefined)?.focus()
                }}>
                {groups.map((g, i) => (
                  <button key={g} role="tab" aria-selected={i === cur} className={'psettings-tab' + (i === cur ? ' active' : '')}
                    onClick={() => go(i)}>{g}</button>
                ))}
              </nav>
              <div className="psettings-page form-grid" role="tabpanel">
                <h4>{groups[cur]}</h4>
                {fields.filter(f => groupOf(f) === groups[cur]).map(renderField)}
              </div>
            </div>
          ) : (
            <div className="form-grid">{fields.map(renderField)}</div>
          )}
          <div className="actions">
            <button className="btn" onClick={props.onClose}>Отмена</button>
            <button className="btn primary" disabled={busy} onClick={save}>Сохранить</button>
          </div>
        </>
      )}
    </Modal>
  )
}

// выбор сервера запоминается до перезапуска приложения
let rememberedServer = ''

export function PluginsView(props: {onChanged: () => void}) {
  const app = useApp()
  const [serverId, setServerIdState] = useState(rememberedServer)
  // Список, модальные окна и действия привязаны к серверу, с которого получены данные:
  // ответ, пришедший после переключения сервера, отбрасывается, а кнопки бьют только в его сервер.
  const [loaded, setLoaded] = useState<{sid: string, list: PluginInfo[]} | null>(null)
  const [error, setError] = useState('')
  const [settings, setSettings] = useState<{sid: string, plugin: PluginInfo} | null>(null)
  const [deleting, setDeleting] = useState<{sid: string, plugin: PluginInfo} | null>(null)
  const reqSeq = useRef(0)
  const [busy, setBusy] = useState(false)

  const current = app.servers.find(s => s.id === serverId) ?? app.servers.find(s => s.state === 'online') ?? app.servers[0]
  const sid = current?.id ?? ''
  const online = current?.state === 'online'
  const setServerId = (id: string) => {
    rememberedServer = id
    setServerIdState(id)
  }

  const load = useCallback(async () => {
    const seq = ++reqSeq.current
    if (!sid || !online) {
      setLoaded(null)
      return
    }
    try {
      const list = await api.listPlugins(sid)
      if (seq !== reqSeq.current) return // пока ждали ответ, сервер сменился или запрошен новый список
      setLoaded({sid, list})
      setError('')
    } catch (e) {
      if (seq !== reqSeq.current) return
      setError(errMsg(e))
    }
  }, [sid, online])

  useEffect(() => {
    setLoaded(null)
    setError('')
    load()
  }, [load])

  const list = loaded && loaded.sid === sid ? loaded.list : null

  async function run(fn: () => Promise<unknown>, ok?: string) {
    try {
      await fn()
      if (ok) app.toast('success', ok)
    } catch (e) {
      app.toast('error', errMsg(e))
    }
    await load()
    props.onChanged()
  }

  async function install() {
    try {
      const p = await api.installPlugin(sid)
      if (!p) return
      const nm = p.name || p.id
      if (p.needs_reapproval) app.toast('success', `Плагин «${nm}» обновлён. Проверьте автора и права и включите плагин заново: подлинность обновления не подтверждается подписью.`)
      else if (p.running) app.toast('success', `Плагин «${nm}» установлен и уже запущен (обновление ранее включённого плагина).`)
      else if (p.enabled) app.toast('success', `Плагин «${nm}» установлен. Он включён, но пока не запущен.`)
      else app.toast('success', `Плагин «${nm}» установлен. Он выключен: проверьте права и включите его вручную.`)
    } catch (e) {
      app.toast('error', errMsg(e))
    }
    await load()
    props.onChanged()
  }

  async function remove() {
    if (!deleting) return
    setBusy(true)
    try {
      await api.deletePlugin(deleting.sid, deleting.plugin.id)
      app.toast('success', 'Плагин удалён')
      setDeleting(null)
    } catch (e) {
      app.toast('error', errMsg(e))
    } finally {
      setBusy(false)
    }
    await load()
    props.onChanged()
  }

  if (app.servers.length === 0) {
    return (
      <div className="page">
        <div className="page-head">
          <h2>Плагины</h2>
          <button className="btn primary" onClick={() => app.goto('servers')}>Перейти в «Серверы»</button>
        </div>
        <Empty>Плагины работают на серверах. Сначала добавьте сервер.</Empty>
      </div>
    )
  }

  return (
    <div className="page">
      <div className="page-head">
        <div className="page-title">
          <h2>Плагины</h2>
          <p className="page-lead">
            Плагин — сторонний код, он выполняется на выбранном сервере. Включайте только те, которым доверяете, и проверяйте права.
          </p>
        </div>
        <div className="toolbar">
          <button className="btn" disabled={!online} onClick={install}>Установить плагин…</button>
        </div>
      </div>
      <div className="filter-bar">
        <label className="inline-field">
          <span className="muted">Сервер</span>
          <select value={sid} onChange={e => setServerId(e.target.value)}>
            {app.servers.map(s => <option key={s.id} value={s.id}>{s.name}{s.state !== 'online' ? ' (недоступен)' : ''}</option>)}
          </select>
        </label>
        <button className="btn" disabled={!online} onClick={() => run(() => api.reloadPlugins(sid), 'Плагины перезагружены')}>Перезагрузить все</button>
      </div>
      <details className="page-more">
        <summary>Установка и обновление плагинов</summary>
        <ul>
          <li>Новый плагин остаётся выключенным, пока вы не включите его вручную.</li>
          <li>
            Обновлённый плагин тоже нужно включить заново: автор в manifest ничем не подтверждён, поэтому устанавливайте обновления
            только из источника, которому доверяете, — новая версия получит данные прежней.
          </li>
          <li>Установка из папки: до 200 файлов и 5 МБ; в именах только латиница, цифры, «.», «_», «-»; скрытые файлы и папки пропускаются.</li>
        </ul>
      </details>
      {!online && (
        <Empty>Сервер «{current?.name}» недоступен{current?.error ? `: ${current.error}` : ''}. Список плагинов появится, когда связь восстановится.</Empty>
      )}
      {online && error && <div className="error-box">{error}</div>}
      {online && list && list.length === 0 && <Empty>На этом сервере плагинов нет. Нажмите «Установить плагин…» и выберите папку плагина.</Empty>}
      {online && loaded && list?.map(p => (
        <div key={p.id} className="card plugin">
          <div className="plugin-head">
            <div className="plugin-title">
              <span className="plugin-name">{p.name}</span>
              <span className={'pill ' + (p.running ? 'ok' : p.enabled ? 'bad' : '')}>{p.running ? 'Работает' : p.enabled ? 'Не запущен' : 'Выключен'}</span>
              <div className="muted small">v{p.version}{p.author && <>, автор {p.author}</>}</div>
            </div>
            <div className="toolbar">
              {p.enabled ? (
                <button className="btn sm" onClick={() => run(() => api.disablePlugin(loaded.sid, p.id))}>Выключить</button>
              ) : (
                <button className="btn sm primary" disabled={!!p.error && !p.name} onClick={() => run(() => api.enablePlugin(loaded.sid, p.id))}>Включить</button>
              )}
              <button className="btn sm" onClick={() => run(() => api.reloadPlugin(loaded.sid, p.id), 'Плагин перезагружен')}>Перезагрузить</button>
              <button className="btn sm" onClick={() => setSettings({sid: loaded.sid, plugin: p})}>Настройки</button>
              <button className="btn sm danger" onClick={() => setDeleting({sid: loaded.sid, plugin: p})}>Удалить</button>
            </div>
          </div>
          {p.description && <p>{p.description}</p>}
          {p.error && <div className="error-box">Ошибка: {p.error}</div>}
          {p.needs_reapproval && (
            <div className="error-box">Плагин обновлён или его права изменились. Проверьте автора и список прав ниже и включите плагин заново, чтобы подтвердить их.</div>
          )}
          {(p.permissions ?? []).length > 0 && (
            <div className="perms">
              <span className="muted small">Права:</span>
              <ul>
                {p.permissions.map(x => (
                  <li key={x} className={DANGEROUS.has(x) ? 'danger-text' : ''}>
                    {DANGEROUS.has(x) && 'Внимание: '}
                    {PERMS[x] ?? x}
                    {x === 'net' && p.net_hosts?.length > 0 && <> (хосты: {p.net_hosts.join(', ')})</>}
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      ))}
      {settings && <SettingsModal serverId={settings.sid} plugin={settings.plugin} onClose={() => setSettings(null)} onSaved={() => setSettings(null)} />}
      {deleting && (
        <Confirm
          title="Удалить плагин?"
          text={`Плагин «${deleting.plugin.name || deleting.plugin.id}» будет удалён с сервера «${app.servers.find(s => s.id === deleting.sid)?.name ?? deleting.sid}» вместе с его настройками и сохранёнными данными безвозвратно.`}
          busy={busy}
          onOk={remove}
          onCancel={() => setDeleting(null)}
        />
      )}
    </div>
  )
}
