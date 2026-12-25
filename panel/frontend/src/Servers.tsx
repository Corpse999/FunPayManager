import {useCallback, useEffect, useRef, useState} from 'react'
import {api, errMsg} from './api'
import {useApp} from './ctx'
import {NodeUpdateModal} from './NodeUpdate'
import {Empty, Field, Modal} from './ui'
import type {AccountPublic, ServerInfo, ServerSecret} from './types'

export const SERVER_STATE_LABEL: Record<string, string> = {
  connecting: 'Подключение…',
  online: 'В сети',
  offline: 'Недоступен',
}

export function lastSeenText(ms: number): string {
  return ms > 0 ? new Date(ms).toLocaleString('ru-RU') : 'ни разу'
}

/** Копирование: Clipboard API, затем запасной вариант через временное поле и execCommand. */
async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // переходим к запасному варианту
  }
  const ta = document.createElement('textarea')
  ta.value = text
  ta.setAttribute('readonly', '')
  ta.style.position = 'fixed'
  ta.style.opacity = '0'
  document.body.appendChild(ta)
  ta.select()
  try {
    return document.execCommand('copy')
  } catch {
    return false
  } finally {
    document.body.removeChild(ta)
  }
}

function CopyBlock(props: {label: string; text: string; short?: boolean}) {
  const app = useApp()
  const pre = useRef<HTMLPreElement>(null)
  async function copy() {
    if (await copyText(props.text)) {
      app.toast('success', `${props.label}: скопировано`)
      return
    }
    // запасной вариант: выделяем текст, пользователь нажмёт Ctrl+C
    const el = pre.current
    if (el) {
      const sel = window.getSelection()
      const r = document.createRange()
      r.selectNodeContents(el)
      sel?.removeAllRanges()
      sel?.addRange(r)
    }
    app.toast('info', 'Не удалось скопировать автоматически: текст выделен, нажмите Ctrl+C')
  }
  return (
    <div className="copy-block">
      <div className="copy-head">
        <strong>{props.label}</strong>
        <button className="btn" onClick={copy}>Копировать</button>
      </div>
      <pre ref={pre} className={props.short ? 'mono-block short' : 'mono-block'}>{props.text}</pre>
    </div>
  )
}

// buildCommand — сборка образа ноды на сервере для панели, собранной из исходников (docs/deployment.md).
function buildCommand(image: string): string {
  return [
    'curl -fsSL https://get.docker.com | sh   # если Docker ещё не установлен',
    'git clone https://github.com/Corpse999/FunPayManager.git /opt/funpay-src',
    `cd /opt/funpay-src && docker build -t ${image} .`,
  ].join('\n')
}

function SecretPanel(props: {secret: ServerSecret; onClose: () => void}) {
  const s = props.secret
  const auto = s.install_command !== ''
  const buildStep = s.image_from_registry
    ? null
    : <li>
        Панель собрана из исходников, поэтому образ ноды нужно собрать на сервере (из того же коммита, что и панель):
        <CopyBlock label="Сборка образа" text={buildCommand(s.image)} />
      </li>
  const manual = (
    <>
      <ol className="steps">
        <li>Установите Docker и Docker Compose на сервере.</li>
        {buildStep}
        <li>
          <b>До</b> вставки ключа создайте закрытую папку и пустой <code>.env</code> с правами <code>600</code>
          (иначе другие пользователи сервера успеют прочитать ключ):
          <CopyBlock label="Подготовка" text={'umask 077\nmkdir -p /opt/funpay-node && chmod 700 /opt/funpay-node && cd /opt/funpay-node\ntouch .env && chmod 600 .env'} />
        </li>
        <li>В этой же сессии вставьте в <code>.env</code> и <code>docker-compose.yml</code> текст ниже (например, <code>nano .env</code>).</li>
        <li>Выполните в этой папке: <code>docker compose up -d</code></li>
        <li>Откройте порт ноды ({s.server.address}) в фаерволе хостинга.</li>
      </ol>
      <CopyBlock label="SECRET_KEY" text={s.secret_key} />
      <CopyBlock label=".env" text={s.env} />
      <CopyBlock label="docker-compose.yml" text={s.compose} />
    </>
  )
  return (
    <Modal title={`Установка ноды: ${s.server.name}`} onClose={props.onClose} wide>
      <div className="error-box">
        Конфигурация установки и SECRET_KEY — как пароль: они дают полный доступ к ноде, её аккаунтам FunPay и плагинам.
        Никому их не передавайте и не вставляйте в чаты.
      </div>
      {auto ? (
        <>
          <ol className="steps">
            <li>Подключитесь к серверу по SSH и станьте root: <code>sudo -i</code></li>
            {buildStep}
            <li>Вставьте в терминал «Команду установки» и нажмите Enter. Секретов в ней нет.</li>
          </ol>
          <CopyBlock label="Команда установки" text={s.install_command} short />
          <ol className="steps" start={buildStep ? 4 : 3}>
            <li>
              Когда установщик попросит, вставьте «Конфигурацию установки» и нажмите Enter. Ввод скрыт: вставленный текст
              не отображается, так и должно быть. Не вставляйте её раньше запроса.
            </li>
          </ol>
          <CopyBlock label="Конфигурация установки" text={s.install_config} short />
          <ol className="steps" start={buildStep ? 5 : 4}>
            <li>Откройте порт ноды ({s.server.address}) в фаерволе хостинга. Через минуту сервер станет «В сети».</li>
          </ol>
          <p className="muted small">
            Скопированный текст остаётся в буфере обмена Windows (журнал Win+V, синхронизация между устройствами). После вставки
            конфигурации очистите буфер, например скопировав любой другой текст.
          </p>
          <details className="manual-install">
            <summary>Установка вручную</summary>
            {manual}
          </details>
        </>
      ) : manual}
      <div className="actions">
        <button className="btn primary" onClick={props.onClose}>Готово</button>
      </div>
    </Modal>
  )
}

function ServerForm(props: {server?: ServerInfo; onClose: () => void; onSaved: (secret?: ServerSecret) => void}) {
  const editing = !!props.server
  const [name, setName] = useState(props.server?.name ?? '')
  const [address, setAddress] = useState(props.server?.address ?? '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  async function save() {
    setError('')
    if (name.trim() === '') return setError('Укажите имя сервера')
    if (address.trim() === '') return setError('Укажите адрес сервера')
    setBusy(true)
    try {
      if (props.server) {
        await api.updateServer(props.server.id, name.trim(), address.trim())
        props.onSaved()
      } else {
        props.onSaved(await api.addServer(name.trim(), address.trim()))
      }
    } catch (e) {
      setError(errMsg(e))
      setBusy(false)
    }
  }

  return (
    <Modal title={editing ? 'Изменить сервер' : 'Добавить сервер'} onClose={props.onClose}>
      <div className="form-grid">
        <Field label="Имя">
          <input value={name} maxLength={100} onChange={e => setName(e.target.value)} />
        </Field>
        <Field label="Адрес" hint="IP или домен, порт необязателен (по умолчанию 7443)">
          <input value={address} placeholder="203.0.113.10 или node.example.com:7443" onChange={e => setAddress(e.target.value)} />
        </Field>
        {error && <div className="error-box">{error}</div>}
        <div className="actions">
          <button className="btn" onClick={props.onClose}>Отмена</button>
          <button className="btn primary" disabled={busy} onClick={save}>{busy ? 'Сохранение…' : editing ? 'Сохранить' : 'Добавить'}</button>
        </div>
      </div>
    </Modal>
  )
}

function DeleteServerModal(props: {server: ServerInfo; busy: boolean; onOk: () => void; onCancel: () => void}) {
  const [typed, setTyped] = useState('')
  const ok = typed.trim() === props.server.name
  return (
    <Modal title="Удалить сервер?" onClose={props.onCancel}>
      <p>
        Сервер «{props.server.name}» будет удалён из панели вместе с ключом доступа. Нода на сервере продолжит работать, но это
        действие необратимо: управлять этой нодой из панели больше не получится. Заново добавленный сервер получит новый SECRET_KEY,
        а нода со старыми данными его не примет. Чтобы подключить её снова, придётся переустановить ноду с новым ключом и пустым
        томом данных: аккаунты FunPay и данные плагинов на ней будут потеряны.
      </p>
      <Field label={`Для подтверждения введите имя сервера: ${props.server.name}`}>
        <input value={typed} autoComplete="off" onChange={e => setTyped(e.target.value)} />
      </Field>
      <div className="actions">
        <button className="btn" onClick={props.onCancel}>Отмена</button>
        <button className="btn danger" disabled={props.busy || !ok} onClick={props.onOk}>Удалить из панели</button>
      </div>
    </Modal>
  )
}

function MigrateBlock(props: {onDone: () => void}) {
  const app = useApp()
  const [legacy, setLegacy] = useState<AccountPublic[]>([])
  const [picked, setPicked] = useState<Set<string>>(new Set())
  const [target, setTarget] = useState('')
  const [busy, setBusy] = useState(false)
  const [result, setResult] = useState<{moved: number; errors: string[]} | null>(null)

  const load = useCallback(async () => {
    try {
      const list = await api.legacyAccounts()
      setLegacy(list ?? [])
      setPicked(new Set((list ?? []).map(a => a.id)))
    } catch (e) {
      app.toast('error', errMsg(e))
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  useEffect(() => {
    load()
  }, [load])

  const online = app.servers.filter(s => s.state === 'online')
  const effective = online.some(s => s.id === target) ? target : online[0]?.id ?? ''

  async function migrate() {
    if (!effective || picked.size === 0) return
    setBusy(true)
    try {
      const r = await api.migrateAccounts(effective, [...picked])
      setResult({moved: r.moved, errors: r.errors ?? []})
      if (r.moved > 0) app.toast('success', `Перенесено аккаунтов: ${r.moved}`)
      await load()
      await app.reloadServers()
      await app.reloadAccounts()
      props.onDone()
    } catch (e) {
      app.toast('error', errMsg(e))
    } finally {
      setBusy(false)
    }
  }

  if (legacy.length === 0 && !result) return null
  return (
    <section className="card migrate-card">
      {legacy.length > 0 && (
        <>
          <h3>Перенос аккаунтов</h3>
          <p>На этом ПК остались аккаунты из прежней версии ({legacy.length}). Перенесите их на сервер.</p>
          <div className="form-grid">
            {legacy.map(a => (
              <label key={a.id} className="check">
                <input
                  type="checkbox"
                  checked={picked.has(a.id)}
                  onChange={e => setPicked(p => {
                    const n = new Set(p)
                    if (e.target.checked) n.add(a.id)
                    else n.delete(a.id)
                    return n
                  })}
                /> {a.name}
              </label>
            ))}
            {online.length === 0 ? (
              <div className="muted">Нет серверов в сети: добавьте сервер и дождитесь подключения.</div>
            ) : (
              <Field label="Сервер назначения">
                <select value={effective} onChange={e => setTarget(e.target.value)}>
                  {online.map(s => <option key={s.id} value={s.id}>{s.name} ({s.address})</option>)}
                </select>
              </Field>
            )}
            <div className="actions">
              <button className="btn primary" disabled={busy || !effective || picked.size === 0} onClick={migrate}>
                {busy ? 'Перенос…' : 'Перенести'}
              </button>
            </div>
          </div>
        </>
      )}
      {result && (
        <div>
          <div>Перенесено: {result.moved}</div>
          {result.errors.length > 0 && (
            <div className="error-box">{result.errors.map((e, i) => <div key={i}>{e}</div>)}</div>
          )}
        </div>
      )}
    </section>
  )
}

export function ServersView() {
  const app = useApp()
  const [editing, setEditing] = useState<ServerInfo | 'new' | null>(null)
  const [deleting, setDeleting] = useState<ServerInfo | null>(null)
  const [secret, setSecret] = useState<ServerSecret | null>(null)
  const [updatingId, setUpdatingId] = useState('')
  const updating = app.servers.find(s => s.id === updatingId)
  const [busy, setBusy] = useState(false)

  async function showKey(s: ServerInfo) {
    try {
      setSecret(await api.serverSecret(s.id))
    } catch (e) {
      app.toast('error', errMsg(e))
    }
  }

  async function remove() {
    if (!deleting) return
    setBusy(true)
    try {
      await api.deleteServer(deleting.id)
      app.toast('success', 'Сервер удалён из панели')
      setDeleting(null)
      await app.reloadServers()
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
        <div className="page-title">
          <h2>Серверы</h2>
          <p className="page-lead">Аккаунты FunPay и плагины работают на ваших серверах (нодах в Docker). Эта панель только управляет ими.</p>
        </div>
        <button className="btn primary" onClick={() => setEditing('new')}>Добавить сервер</button>
      </div>
      <MigrateBlock onDone={() => undefined} />
      {app.servers.length === 0 ? (
        <Empty>Серверов пока нет. Добавьте сервер и установите на него ноду.</Empty>
      ) : (
        <div className="surface table-scroll">
        <table className="table servers-table">
          <thead>
            <tr><th>Сервер</th><th>Адрес</th><th>Версия</th><th className="num">Аккаунтов</th><th>Последняя связь</th><th /></tr>
          </thead>
          <tbody>
            {app.servers.map(s => (
              <tr key={s.id}>
                <td className="server-cell">
                  <div className="nowrap">
                    <span className={'dot ' + s.state} title={SERVER_STATE_LABEL[s.state] ?? s.state} /> {s.name}
                  </div>
                  <div className="muted small nowrap">{SERVER_STATE_LABEL[s.state] ?? s.state}</div>
                  {s.error && s.state !== 'online' && <div className="muted small server-error" title={s.error}>{s.error}</div>}
                </td>
                <td><code>{s.address}</code></td>
                <td>{s.version || '—'}</td>
                <td className="num">{s.accounts}</td>
                <td>{lastSeenText(s.last_seen)}</td>
                <td className="row-actions">
                  <button
                    className="btn sm"
                    disabled={s.state !== 'online'}
                    title={s.state === 'online' ? undefined : 'Доступно, когда сервер в сети'}
                    onClick={() => setUpdatingId(s.id)}
                  >
                    Обновить
                  </button>
                  <button className="btn sm" onClick={() => showKey(s)}>Ключ установки</button>
                  <button className="btn sm" onClick={() => setEditing(s)}>Изменить</button>
                  <button className="btn sm danger" onClick={() => setDeleting(s)}>Удалить</button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        </div>
      )}
      {editing && (
        <ServerForm
          server={editing === 'new' ? undefined : editing}
          onClose={() => setEditing(null)}
          onSaved={async sec => {
            setEditing(null)
            await app.reloadServers()
            if (sec) setSecret(sec)
          }}
        />
      )}
      {updating && (
        <NodeUpdateModal
          server={updating}
          onClose={() => setUpdatingId('')}
          onShowInstall={() => {
            setUpdatingId('')
            showKey(updating)
          }}
        />
      )}
      {secret && <SecretPanel secret={secret} onClose={() => setSecret(null)} />}
      {deleting && <DeleteServerModal server={deleting} busy={busy} onOk={remove} onCancel={() => setDeleting(null)} />}
    </div>
  )
}
