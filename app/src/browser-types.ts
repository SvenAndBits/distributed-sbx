export interface DesktopBrowserState {
  id: string
  title: string
  url: string
  loading: boolean
  /** The current document completed a successful main-frame load. */
  loaded: boolean
  canGoBack: boolean
  canGoForward: boolean
  error?: string
  closed?: boolean
}

export interface DesktopBrowserCreate {
  /** A website-requested child inherits this live native tab's policy and cookies. */
  openerId?: string
  kind?: 'relay' | 'public'
  id: string
  url: string
  title: string
}

export interface DesktopBrowserNewWindow {
  openerId: string
  url: string
}

export interface DesktopBrowserView {
  id: string
  bounds: { x: number; y: number; width: number; height: number }
}

export type DesktopBrowserAction = 'back' | 'forward' | 'reload' | 'stop' | 'focus' | 'devtools'
