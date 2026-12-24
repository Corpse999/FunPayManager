import {Component} from 'react'
import type {ReactNode} from 'react'
import {errMsg} from './api'

// Ошибка отрисовки без границы убирает со страницы весь интерфейс, вместе с кнопками окна (рамки у него нет).
// resetKey: когда он меняется, после сбоя содержимое показывается снова; без сбоя его состояние не трогаем.
export class ErrorBoundary extends Component<{children: ReactNode; header?: ReactNode; resetKey?: string}, {error: unknown; failed: boolean}> {
  state = {error: undefined as unknown, failed: false}

  static getDerivedStateFromError(error: unknown) {
    return {error, failed: true}
  }

  componentDidUpdate(prev: {resetKey?: string}) {
    if (this.state.failed && prev.resetKey !== this.props.resetKey) this.setState({error: undefined, failed: false})
  }

  render() {
    if (!this.state.failed) return this.props.children
    const screen = (
      <div className="lock-wrap">
        <div className="lock-card" role="alert">
          <h2>Не удалось показать страницу</h2>
          <p className="muted">Аккаунты и плагины на серверах продолжают работать. Перезагрузите интерфейс, а если ошибка повторится, откройте «Журнал».</p>
          <div className="error-box">{errMsg(this.state.error)}</div>
          <button type="button" className="btn primary" onClick={() => window.location.reload()}>Перезагрузить интерфейс</button>
        </div>
      </div>
    )
    if (!this.props.header) return screen
    return <div className="app-frame">{this.props.header}<div className="app-content">{screen}</div></div>
  }
}
