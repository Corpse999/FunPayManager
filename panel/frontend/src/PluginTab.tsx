import {useCallback, useEffect, useRef, useState} from 'react'
import {api, errMsg} from './api'
import {pluginUiBus, useApp} from './ctx'
import {Empty, TextArea} from './ui'
import type {UINode} from './types'

type Values = Record<string, string | boolean>

// Всё, что приходит от плагина, выводится только текстовыми узлами React (никакого HTML).
const text = (v: unknown): string => (v === undefined || v === null ? '' : String(v))

function optionList(raw: unknown[] | undefined): {value: string; label: string}[] {
  return (raw ?? []).map(o => {
    if (o && typeof o === 'object') {
      const r = o as {value?: unknown; label?: unknown}
      return {value: text(r.value), label: text(r.label ?? r.value)}
    }
    return {value: text(o), label: text(o)}
  })
}

function collect(n: UINode | undefined, out: Values) {
  if (!n) return
  if (n.id) {
    if (n.type === 'checkbox') out[n.id] = n.value === true
    else if (n.type === 'select') {
      const opts = optionList(n.options)
      const cur = text(n.value)
      out[n.id] = opts.length > 0 && !opts.some(o => o.value === cur) ? opts[0].value : cur
    } else if (n.type === 'input' || n.type === 'textarea') out[n.id] = text(n.value)
  }
  n.children?.forEach(c => collect(c, out))
}

function Node(props: {n: UINode; values: Values; setValue: (id: string, v: string | boolean) => void; act: (id: string) => void; busy: boolean}) {
  const {n, values, setValue, act, busy} = props
  const sub = (c: UINode, i: number) => <Node key={i} {...props} n={c} />
  switch (n.type) {
    case 'text':
      return <p className="ui-text">{text(n.text)}</p>
    case 'heading': {
      const lv = n.level === 1 ? 'h2' : n.level === 3 ? 'h4' : 'h3'
      const H = lv as 'h2'
      return <H>{text(n.text)}</H>
    }
    case 'table':
      return (
        <div className="surface table-scroll">
        <table className="table">
          <thead><tr>{(n.columns ?? []).map((c, i) => <th key={i}>{text(c)}</th>)}</tr></thead>
          <tbody>
            {(n.rows ?? []).map((r, i) => <tr key={i}>{(r ?? []).map((c, j) => <td key={j} className="wrap">{text(c)}</td>)}</tr>)}
          </tbody>
        </table>
        </div>
      )
    case 'button':
      return <button className="btn primary" disabled={busy || !n.id} onClick={() => n.id && act(n.id)}>{text(n.label)}</button>
    case 'input':
      return (
        <label className="field">
          <span className="field-label">{text(n.label)}</span>
          <input placeholder={text(n.placeholder)} value={text(values[n.id ?? ''])} onChange={e => n.id && setValue(n.id, e.target.value)} />
        </label>
      )
    case 'textarea':
      return (
        <label className="field">
          <span className="field-label">{text(n.label)}</span>
          <TextArea rows={4} aria-label={text(n.label)} placeholder={text(n.placeholder)} value={text(values[n.id ?? ''])} onChange={e => n.id && setValue(n.id, e.target.value)} />
        </label>
      )
    case 'select':
      return (
        <label className="field">
          <span className="field-label">{text(n.label)}</span>
          <select value={text(values[n.id ?? ''])} onChange={e => n.id && setValue(n.id, e.target.value)}>
            {optionList(n.options).map(o => <option key={o.value} value={o.value}>{o.label}</option>)}
          </select>
        </label>
      )
    case 'checkbox':
      return (
        <label className="check">
          <input type="checkbox" checked={values[n.id ?? ''] === true} onChange={e => n.id && setValue(n.id, e.target.checked)} /> {text(n.label)}
        </label>
      )
    case 'row':
      return <div className="ui-row">{(n.children ?? []).map(sub)}</div>
    case 'column':
      return <div className="ui-column">{(n.children ?? []).map(sub)}</div>
    default:
      return null
  }
}

export function PluginTabView(props: {serverId: string; pluginId: string; tabId: string; title: string}) {
  const app = useApp()
  const [tree, setTree] = useState<UINode | null>(null)
  const [values, setValues] = useState<Values>({})
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const alive = useRef(true)

  const render = useCallback(async () => {
    try {
      const raw = await api.renderPluginTab(props.serverId, props.pluginId, props.tabId)
      if (!alive.current) return
      const t = JSON.parse(raw) as UINode
      const v: Values = {}
      collect(t, v)
      setTree(t)
      setValues(v)
      setError('')
    } catch (e) {
      if (alive.current) setError(errMsg(e))
    }
  }, [props.serverId, props.pluginId, props.tabId])

  useEffect(() => {
    alive.current = true
    setTree(null)
    render()
    return () => {
      alive.current = false
    }
  }, [render])

  useEffect(
    () =>
      pluginUiBus.subscribe(ev => {
        if (ev.kind === 'refresh' && ev.server_id === props.serverId && ev.plugin_id === props.pluginId && (!ev.tab_id || ev.tab_id === props.tabId)) render()
      }),
    [props.serverId, props.pluginId, props.tabId, render],
  )

  async function act(actionId: string) {
    setBusy(true)
    try {
      await api.pluginTabAction(props.serverId, props.pluginId, props.tabId, actionId, values)
      await render()
    } catch (e) {
      app.toast('error', errMsg(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="page">
      <div className="page-head">
        <h2><bdi>{props.title}</bdi></h2>
        <button className="btn" onClick={render}>Обновить</button>
      </div>
      <p className="plugin-note">Эту вкладку показывает плагин <b>{props.pluginId}</b>, а не FunPay Manager. Не вводите здесь golden_key, SECRET_KEY и пароли.</p>
      {error && <div className="error-box">{error}</div>}
      {!tree && !error && <Empty>Загрузка…</Empty>}
      {tree && <Node n={tree} values={values} setValue={(id, v) => setValues(p => ({...p, [id]: v}))} act={act} busy={busy} />}
    </div>
  )
}
