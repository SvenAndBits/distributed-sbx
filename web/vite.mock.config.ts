import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'

import { defineConfig } from 'vite'
import { terminalPalette } from './vite/terminal-palette.ts'

/**
 * The mock page: `web/mock/` built into `web/mock-dist/`. Same plugins as the
 * app, so a mock is painted by the app's own stylesheet and components.
 */
export default defineConfig({
  root: 'mock',
  base: './',
  define: { __VERSION__: JSON.stringify('mock') },
  plugins: [terminalPalette(), react(), tailwindcss()],
  build: { outDir: '../mock-dist', emptyOutDir: true },
})
