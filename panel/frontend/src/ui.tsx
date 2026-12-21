import {ReactNode, useEffect, useRef} from 'react'

// Стек открытых модальных окон: Escape закрывает только верхнее.
const modalStack: symbol[] = []

export function Modal(props: {title: string; onClose: () => void; children: ReactNode; wide?: boolean}) {
  const closeRef = useRef(props.onClose)
  closeRef.current = props.onClose
  useEffect(() => {
    const me = Symbol('modal')
    modalStack.push(me)
    const h = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && modalStack[modalStack.length - 1] === me) closeRef.current()
    }
    window.addEventListener('keydown', h)
    return () => {
      window.removeEventListener('keydown', h)
      const i = modalStack.indexOf(me)
      if (i >= 0) modalStack.splice(i, 1)
    }
  }, [])
  return (
    <div className="modal-back" onMouseDown={e => e.target === e.currentTarget && props.onClose()}>
      <div className={'modal' + (props.wide ? ' wide' : '')} role="dialog" aria-modal="true">
        <div className="modal-head">
          <h3>{props.title}</h3>
          <button className="btn ghost" onClick={props.onClose} aria-label="Закрыть">✕</button>
        </div>
        <div className="modal-body">{props.children}</div>
      </div>
    </div>
  )
}

export function Confirm(props: {title: string; text: string; okLabel?: string; busy?: boolean; onOk: () => void; onCancel: () => void}) {
  return (
    <Modal title={props.title} onClose={props.onCancel}>
      <p>{props.text}</p>
      <div className="actions">
        <button className="btn" onClick={props.onCancel}>Отмена</button>
        <button className="btn danger" disabled={props.busy} onClick={props.onOk}>{props.okLabel ?? 'Удалить'}</button>
      </div>
    </Modal>
  )
}

export function Empty(props: {children: ReactNode}) {
  return <div className="empty">{props.children}</div>
}

export function Field(props: {label: string; error?: string; hint?: string; children: ReactNode}) {
  return (
    <label className={'field' + (props.error ? ' has-error' : '')}>
      <span className="field-label">{props.label}</span>
      {props.children}
      {props.hint && <span className="hint">{props.hint}</span>}
      {props.error && <span className="field-error">{props.error}</span>}
    </label>
  )
}

// Строка настройки: название и пояснение слева, элемент управления справа.
// as="label" делает всю строку кликабельной для переключателей и списков.
export function SettingRow(props: {title: ReactNode; hint?: ReactNode; children?: ReactNode; as?: 'div' | 'label'}) {
  const Tag = props.as ?? 'div'
  return (
    <Tag className={'set-row' + (Tag === 'label' ? ' clickable' : '')}>
      <span className="set-row-text">
        <span className="set-row-title">{props.title}</span>
        {props.hint && <span className="set-row-hint">{props.hint}</span>}
      </span>
      {props.children != null && <span className="set-row-control">{props.children}</span>}
    </Tag>
  )
}
