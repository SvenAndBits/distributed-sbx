import { inDesktopShell, writeThroughShell } from '../api/desktop.ts'

/**
 * Putting a string the page already has on the clipboard.
 *
 * One pair of functions rather than a copy of them per button, because the
 * awkward half is the same everywhere: `navigator.clipboard` needs a secure
 * context and this app is served over plain HTTP often enough that a control
 * which silently does nothing would be worse than no control. So copying is
 * offered rather than assumed — `canCopy` is what a caller asks before drawing
 * one, and what stands in its place is the caller's business.
 *
 * In the desktop shell the write goes through its narrow preload bridge, the
 * same path the terminal's copies use. That seam is `ui/clipboard.ts`, which is
 * about text leaving a session; this is about text the page is already showing.
 */
export function canCopy(): boolean {
  return inDesktopShell() || (typeof navigator !== 'undefined' && navigator.clipboard !== undefined)
}

export function copyText(text: string): Promise<void> {
  return inDesktopShell() ? writeThroughShell(text) : navigator.clipboard.writeText(text)
}
