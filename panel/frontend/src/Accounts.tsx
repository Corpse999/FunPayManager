import {useState} from 'react'
import {api, errMsg} from './api'
import {useApp} from './ctx'
import {Confirm, Empty, Field, Modal} from './ui'
import type {Account, AccountInput} from './types'

export const STATE_LABEL: Record<string, string> = {
  disabled: 'Выключен',
  connecting: 'Подключение…',
  online: 'Онлайн',
  error: 'Ошибка',
  unauthorized: 'Ключ недействителен',
  offline: 'Сервер недоступен',
}

export function StatusDot(props: {state: string}) {
  return <span className={'dot ' + props.state} title={STATE_LABEL[props.state] ?? props.state} />
}

function emptyInput(): AccountInput {
  return {
    id: '', server_id: '', name: '', golden_key: '', user_agent: '', enabled: true,
    proxy_enabled: false, proxy_type: 'http', proxy_host: '', proxy_port: 8080,
    proxy_username: '', proxy_password: '', clear_proxy_auth: false,
  }
}

function fromPublic(a: Account): AccountInput {
  return {
    ...emptyInput(), id: a.id, server_id: a.server_id, name: a.name, user_agent: a.user_agent, enabled: a.enabled,
    proxy_enabled: a.proxy_enabled, proxy_type: a.proxy_type || 'http', proxy_host: a.proxy_host,
    proxy_port: a.proxy_port || 8080,
  }
}

function AccountForm(props: {account?: Account; onClose: () => void; onSaved: () => void}) {
  const app = useApp()
  const editing = !!props.account
  const onlineServers = app.servers.filter(s => s.state === 'online')
  const [f, setF] = useState<AccountInput>(() => {
    if (props.account) return fromPublic(props.account)
    const first = app.servers.find(s => s.state === 'online') ?? app.servers[0]
    return {...emptyInput(), server_id: first?.id ?? ''}
  })
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const set = <K extends keyof AccountInput>(k: K, v: AccountInput[K]) => setF(p => ({...p, [k]: v}))
  const hasAuth = props.account?.has_proxy_auth ?? false

  async function save() {
    setError('')
    if (!editing && f.server_id === '') return setError('Выберите сервер')
    if (f.name.trim() === '') return setError('Укажите имя аккаунта')
    if (!editing && f.golden_key.trim() === '') return setError('Укажите golden_key')
    setBusy(true)
    try {
      if (editing) await api.updateAccount(f)
      else await api.addAccount(f)
      props.onSaved()
    } catch (e) {
      setError(errMsg(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal title={editing ? 'Изменить аккаунт' : 'Добавить аккаунт'} onClose={props.onClose}>
      {!editing && app.servers.length === 0 ? (
        <>
          <p>Аккаунты FunPay работают на сервере. Сначала добавьте сервер.</p>
          <div className="actions">
            <button className="btn" onClick={props.onClose}>Отмена</button>
            <button className="btn primary" onClick={() => { props.onClose(); app.goto('servers') }}>Перейти в «Серверы»</button>
          </div>
        </>
      ) : (
      <div className="form-grid">
        {editing ? (
          <Field label="Сервер" hint="Сервер аккаунта изменить нельзя">
            <input value={props.account?.server_name || '—'} readOnly disabled />
          </Field>
        ) : (
          <Field label="Сервер" hint={onlineServers.length === 0 ? 'Нет серверов в сети: подключение нового аккаунта сейчас невозможно' : undefined}>
            <select value={f.server_id} onChange={e => set('server_id', e.target.value)}>
              {app.servers.map(s => (
                <option key={s.id} value={s.id} disabled={s.state !== 'online'}>
                  {s.name} ({s.address}){s.state !== 'online' ? ' — недоступен' : ''}
                </option>
              ))}
            </select>
          </Field>
        )}
        <Field label="Имя (для списка)">
          <input value={f.name} maxLength={100} onChange={e => set('name', e.target.value)} />
        </Field>
        <Field label="golden_key" hint={editing ? 'Оставьте пустым, чтобы не менять' : 'Cookie golden_key с funpay.com'}>
          <input type="password" autoComplete="off" value={f.golden_key} onChange={e => set('golden_key', e.target.value)} />
        </Field>
        <Field label="User-Agent" hint="Пусто — стандартный браузерный">
          <input value={f.user_agent} maxLength={512} onChange={e => set('user_agent', e.target.value)} />
        </Field>
        <label className="check">
          <input type="checkbox" checked={f.enabled} onChange={e => set('enabled', e.target.checked)} /> Аккаунт включён (опрос FunPay)
        </label>
        <label className="check">
          <input type="checkbox" checked={f.proxy_enabled} onChange={e => set('proxy_enabled', e.target.checked)} /> Использовать прокси
        </label>
        {f.proxy_enabled && (
          <fieldset className="proxy-box">
            <legend>Прокси</legend>
            <div className="row2">
              <Field label="Тип">
                <select value={f.proxy_type} onChange={e => set('proxy_type', e.target.value)}>
                  <option value="http">http</option>
                  <option value="https">https</option>
                  <option value="socks5">socks5</option>
                </select>
              </Field>
              <Field label="Порт">
                <input type="number" min={1} max={65535} value={f.proxy_port} onChange={e => set('proxy_port', Number(e.target.value))} />
              </Field>
            </div>
            <Field label="Хост">
              <input value={f.proxy_host} onChange={e => set('proxy_host', e.target.value)} />
            </Field>
            <div className="row2">
              <Field label="Логин">
                <input autoComplete="off" value={f.proxy_username} onChange={e => set('proxy_username', e.target.value)} />
              </Field>
              <Field label="Пароль">
                <input type="password" autoComplete="off" value={f.proxy_password} onChange={e => set('proxy_password', e.target.value)} />
              </Field>
            </div>
            {editing && hasAuth && (
              <>
                <div className="hint">Логин и пароль прокси сохранены. Оставьте поля пустыми, чтобы не менять.</div>
                <label className="check">
                  <input type="checkbox" checked={f.clear_proxy_auth} onChange={e => set('clear_proxy_auth', e.target.checked)} /> Удалить сохранённые логин и пароль
                </label>
              </>
            )}
          </fieldset>
        )}
        {error && <div className="error-box">{error}</div>}
        <div className="actions">
          <button className="btn" onClick={props.onClose}>Отмена</button>
          <button className="btn primary" disabled={busy} onClick={save}>{busy ? 'Сохранение…' : 'Сохранить'}</button>
        </div>
      </div>
      )}
    </Modal>
  )
}

export function AccountsView() {
  const app = useApp()
  const [editing, setEditing] = useState<Account | 'new' | null>(null)
  const [deleting, setDeleting] = useState<Account | null>(null)
  const [busy, setBusy] = useState(false)

  async function remove() {
    if (!deleting) return
    setBusy(true)
    try {
      await api.deleteAccount(deleting.id)
      app.toast('success', 'Аккаунт удалён')
      setDeleting(null)
      await app.reloadAccounts()
    } catch (e) {
      app.toast('error', errMsg(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="page">
      <div className="page-head">
        <h2>Аккаунты</h2>
        <button className="btn primary" onClick={() => setEditing('new')}>Добавить аккаунт</button>
      </div>
      {app.accounts.length === 0 ? (
        <Empty>Аккаунтов пока нет. Добавьте сервер и аккаунт FunPay по golden_key.</Empty>
      ) : (
        <div className="surface table-scroll">
        <table className="table accounts-table">
          <thead>
            <tr><th>Имя</th><th>Сервер</th><th>Статус</th><th>Пользователь</th><th className="num">Баланс</th><th>Прокси</th><th /></tr>
          </thead>
          <tbody>
            {app.accounts.map(a => {
              const st = app.statuses[a.id]
              const state = a.enabled ? st?.state ?? 'connecting' : 'disabled'
              return (
                <tr key={a.id}>
                  <td>{a.name}</td>
                  <td>{a.server_name || '—'}</td>
                  <td>
                    <span className="nowrap"><StatusDot state={state} /> {STATE_LABEL[state]}</span>
                    {st?.error && state !== 'online' && <div className="muted small">{st.error}</div>}
                  </td>
                  <td>{st?.username || '—'}</td>
                  <td className="num nowrap">{st?.balance || '—'}</td>
                  <td>{a.proxy_enabled ? `${a.proxy_type}://${a.proxy_host}:${a.proxy_port}` : 'нет'}</td>
                  <td className="row-actions">
                    <button className="btn sm" onClick={() => setEditing(a)}>Изменить</button>
                    <button className="btn sm danger" onClick={() => setDeleting(a)}>Удалить</button>
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
        </div>
      )}
      {editing && (
        <AccountForm
          account={editing === 'new' ? undefined : editing}
          onClose={() => setEditing(null)}
          onSaved={async () => {
            setEditing(null)
            await app.reloadAccounts()
          }}
        />
      )}
      {deleting && (
        <Confirm
          title="Удалить аккаунт?"
          text={`Аккаунт «${deleting.name}» и его ключи будут удалены с сервера «${deleting.server_name}».`}
          busy={busy}
          onOk={remove}
          onCancel={() => setDeleting(null)}
        />
      )}
    </div>
  )
}
