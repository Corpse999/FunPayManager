import {createContext, useContext, useLayoutEffect, useState} from 'react'
import type {ReactNode} from 'react'

type Theme = 'system' | 'light' | 'dark'
const key = 'funpay-manager-theme'

function readTheme(): Theme {
  try {
    const value = localStorage.getItem(key)
    if (value === 'light' || value === 'dark') return value
  } catch { /* Storage may be unavailable. */ }
  return 'system'
}

const ThemeContext = createContext<{theme: Theme; setTheme: (theme: Theme) => void} | null>(null)

export function ThemeProvider({children}: {children: ReactNode}) {
  const [theme, setTheme] = useState<Theme>(readTheme)

  useLayoutEffect(() => {
    if (theme === 'system') delete document.documentElement.dataset.theme
    else document.documentElement.dataset.theme = theme
    try { localStorage.setItem(key, theme) } catch { /* Keep the current session usable. */ }
  }, [theme])

  return <ThemeContext.Provider value={{theme, setTheme}}>{children}</ThemeContext.Provider>
}

export function ThemeControl() {
  const context = useContext(ThemeContext)
  if (!context) throw new Error('ThemeControl requires ThemeProvider')
  const {theme, setTheme} = context

  return (
    <label className="switch-row theme-row">
      <span>Тема<span className="hint">«Системная» следует настройке Windows</span></span>
      <select aria-label="Тема интерфейса" value={theme} onChange={e => setTheme(e.target.value as Theme)}>
        <option value="system">Системная</option>
        <option value="light">Светлая</option>
        <option value="dark">Тёмная</option>
      </select>
    </label>
  )
}
