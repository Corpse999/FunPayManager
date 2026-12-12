import {Quit, WindowMinimise, WindowToggleMaximise} from '../wailsjs/runtime/runtime'

export function WindowBar() {
  return (
    <header className="window-bar">
      <div className="window-drag">FunPay Manager</div>
      <WindowControls />
    </header>
  )
}

export function WindowControls() {
  return (
      <div className="window-controls">
        <button type="button" aria-label="Свернуть окно" title="Свернуть" onClick={WindowMinimise}>
          <svg viewBox="0 0 16 16" aria-hidden="true"><path d="M3 8h10" /></svg>
        </button>
        <button type="button" aria-label="Развернуть или восстановить окно" title="Развернуть или восстановить" onClick={WindowToggleMaximise}>
          <svg viewBox="0 0 16 16" aria-hidden="true"><rect x="3.5" y="3.5" width="9" height="9" /></svg>
        </button>
        <button type="button" className="window-close" aria-label="Закрыть окно" title="Закрыть" onClick={Quit}>
          <svg viewBox="0 0 16 16" aria-hidden="true"><path d="m4 4 8 8M12 4l-8 8" /></svg>
        </button>
      </div>
  )
}
