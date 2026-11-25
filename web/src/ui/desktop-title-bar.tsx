import type { ReactNode } from 'react'

import { inDesktopShell } from '../api/desktop.ts'

/**
 * Window chrome for the desktop states that do not render the hub header.
 * `children` stand on its right, the hub tabs on the login screen.
 */
export function DesktopTitleBar({ children }: { children?: ReactNode }) {
  if (!inDesktopShell()) return null

  return (
    <header className="desktop-title-bar fixed inset-x-0 top-0 z-40 h-13 border-b border-line bg-surface">
      <div className="desktop-title-bar-content flex items-center px-4">
        <span className="text-base font-semibold tracking-tight">Distributed</span>
        <span className="flex-1" />
        {children}
      </div>
    </header>
  )
}
