import type { HubClient } from '../api/client.ts'
import type { BrowserRequest } from '../api/types.ts'
import type { OpenInTab, PageModifiers } from '../ui/topic-pages.tsx'

type API = Pick<HubClient, 'origin' | 'handleBrowserRequest'>
export interface RequestStatus {
  busy?: boolean
  handedOff?: boolean
  error?: string
}

/** Never put query strings, fragments or URL credentials in request labels. */
export function browserRequestAddress(request: BrowserRequest): string {
  try {
    const url = new URL(request.url)
    return url.origin + url.pathname
  } catch {
    // Persisted caller input must not crash the sidebar when browser parsing differs from Go.
    return 'Invalid browser URL'
  }
}

/** Tab-local durable reservations survive React remounts and renderer reloads. */
export class BrowserRequests {
  private readonly busy = new Set<string>()
  private readonly errors = new Map<string, string>()
  private readonly prefix: string

  constructor(
    private readonly api: API,
    private readonly storage: Pick<Storage, 'getItem' | 'setItem'>,
    private readonly openInTab: OpenInTab,
    private readonly changed: () => void,
  ) {
    this.prefix = `browser-requests:${encodeURIComponent(api.origin)}:`
  }

  private read(id: string) {
    return this.storage.getItem(this.prefix + id)
  }

  private write(id: string, state: 'attempted' | 'handed-off' | 'handled') {
    this.storage.setItem(this.prefix + id, state)
  }

  status(id: string): RequestStatus {
    const state = this.read(id)
    return {
      busy: this.busy.has(id),
      handedOff: state === 'handed-off' || state === 'handled',
      error: this.errors.get(id),
    }
  }

  /** Each authoritative poll supplies identities, even when its count is unchanged. */
  async process(requests: BrowserRequest[]): Promise<void> {
    const ids = new Set(requests.map((request) => request.id))
    for (const id of this.errors.keys()) {
      if (!ids.has(id)) this.errors.delete(id) // Another client handled this request.
    }
    await Promise.all(
      requests.map((request) => {
        // An in-flight handoff or acknowledgement must not have a second owner.
        if (this.busy.has(request.id)) return undefined
        const state = this.read(request.id)
        if (state === 'handed-off') return this.dismiss(request)
        if (state === null) return this.open(request)
        return undefined
      }),
    )
    this.changed()
  }

  /** Called directly in the click: reserve a browser tab before the first await. */
  async open(request: BrowserRequest, modifiers?: PageModifiers): Promise<void> {
    if (this.busy.has(request.id)) return // Protect the gesture from repeated clicks.
    if (this.status(request.id).handedOff) return this.dismiss(request)
    this.busy.add(request.id)
    this.errors.delete(request.id)
    try {
      this.write(request.id, 'attempted')
      this.changed()
      await this.openInTab({
        source: {
          kind: 'url',
          topicId: request.topicId,
          url: request.url,
          title: browserRequestAddress(request),
        },
        modifiers,
      })
      this.write(request.id, 'handed-off')
      await this.acknowledge(request)
    } catch (error) {
      // Relay/IPC/browser failures can carry login secrets and single-use tickets.
      this.errors.set(
        request.id,
        error instanceof Error && error.message === 'The browser blocked the new tab'
          ? 'Popup blocked'
          : 'Browser request could not open',
      )
    } finally {
      this.busy.delete(request.id)
      this.changed()
    }
  }

  async dismiss(request: BrowserRequest): Promise<void> {
    if (this.busy.has(request.id)) return // Share one acknowledgement with the opener.
    this.busy.add(request.id)
    this.errors.delete(request.id)
    try {
      // Dismissal also owes only acknowledgement after reload, never another open.
      this.write(request.id, 'handed-off')
      this.changed()
      await this.acknowledge(request)
    } finally {
      this.busy.delete(request.id)
      this.changed()
    }
  }

  private async acknowledge(request: BrowserRequest) {
    try {
      await this.api.handleBrowserRequest(request.id)
      this.write(request.id, 'handled')
      this.errors.delete(request.id)
    } catch {
      this.errors.set(request.id, 'Acknowledgement failed')
    }
  }
}
