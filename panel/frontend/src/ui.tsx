import {KeyboardEvent as ReactKeyboardEvent, PointerEvent as ReactPointerEvent, ReactNode, TextareaHTMLAttributes, useEffect, useRef, useState} from 'react'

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

/** «★★★★☆» */
export function starsText(n: number): string {
  const k = Math.max(0, Math.min(5, Math.round(n) || 0))
  return '★'.repeat(k) + '☆'.repeat(5 - k)
}

export const FIELD_MIN = 40 // одна строка текста с отступами: ниже поле не сжимается

/**
 * Полоска, которой меняют высоту поля ввода: перетаскивание, стрелки, двойной щелчок — исходная высота.
 * edge — с какой стороны поля она стоит; onDone — пользователь закончил менять высоту.
 */
export function ResizeGrip(props: {edge: 'top' | 'bottom'; height: number; max: number; onChange: (h: number) => void; onDone?: (h: number) => void; onReset: () => void}) {
  const {height, max, onChange} = props
  const drag = useRef<{y: number; h: number} | null>(null)
  const sign = props.edge === 'top' ? -1 : 1 // поле растёт в сторону полоски
  const clamp = (h: number) => Math.round(Math.max(FIELD_MIN, Math.min(max, h)))
  function onDown(e: ReactPointerEvent<HTMLDivElement>) {
    if (e.button !== 0) return
    e.preventDefault()
    e.currentTarget.setPointerCapture(e.pointerId)
    drag.current = {y: e.clientY, h: height}
  }
  function onMove(e: ReactPointerEvent<HTMLDivElement>) {
    const d = drag.current
    if (d) onChange(clamp(d.h + sign * (e.clientY - d.y)))
  }
  function onUp() {
    if (!drag.current) return
    drag.current = null
    props.onDone?.(height)
  }
  function onKey(e: ReactKeyboardEvent<HTMLDivElement>) {
    const step = e.key === 'ArrowUp' ? -20 : e.key === 'ArrowDown' ? 20 : 0
    if (!step) return
    e.preventDefault()
    const h = clamp(height + sign * step)
    onChange(h)
    props.onDone?.(h)
  }
  return (
    <div className={'grip ' + props.edge} role="separator" aria-orientation="horizontal" aria-label="Изменить высоту поля ввода"
      aria-valuemin={FIELD_MIN} aria-valuemax={max} aria-valuenow={height} tabIndex={0}
      title="Потяните, чтобы изменить высоту поля. Двойной щелчок — исходная высота"
      onPointerDown={onDown} onPointerMove={onMove} onPointerUp={onUp} onPointerCancel={onUp} onKeyDown={onKey}
      onClick={e => e.preventDefault() /* внутри label щелчок перевёл бы фокус в поле */} onDoubleClick={props.onReset} />
  )
}

/** Многострочное поле формы. Высоту меняет полоска под ним, как у поля сообщения в чате. */
export function TextArea({rows, ...rest}: TextareaHTMLAttributes<HTMLTextAreaElement> & {rows: number}) {
  const initial = Math.round(rows * 14 * 1.45) + 18 // строки, отступы и рамка
  const [height, setHeight] = useState(initial)
  return (
    <span className="textarea-box">
      <textarea {...rest} style={{height}} />
      <ResizeGrip edge="bottom" height={height} max={600} onChange={setHeight} onReset={() => setHeight(initial)} />
    </span>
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
