import React from 'react'
import {createRoot} from 'react-dom/client'
import './style.css'
import App from './App'
import {ErrorBoundary} from './ErrorBoundary'
import {WindowBar} from './WindowBar'
import {ThemeProvider} from './ThemeControl'

const container = document.getElementById('root')

const root = createRoot(container!)

root.render(
    <React.StrictMode>
        <ThemeProvider><ErrorBoundary header={<WindowBar />}><App /></ErrorBoundary></ThemeProvider>
    </React.StrictMode>
)
