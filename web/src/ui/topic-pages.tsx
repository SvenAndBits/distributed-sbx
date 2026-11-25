import { createContext, useCallback, useContext, useEffect, useRef, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import { type DesktopBrowserState, inDesktopShell, openThroughShell } from '../api/desktop.ts'
import type { RelayLeaseRequest } from '../api/types.ts'
import { loopbackTarget, openRelay } from './relay.ts'

/** Keep the source, never a single-use bootstrap. Relay external opens ask again. */
export type TopicPageRequest =
  | { kind: 'port'; topicId: string; request: RelayLeaseRequest; path: string; title: string }
  | { kind: 'url'; topicId: string; url: string; title: string }

export interface TopicPage {
  id: string
  source: TopicPageRequest
  deduplicationKey: string
  expectedURL?: string
  state: DesktopBrowserState
  ready: boolean
}

type PageAPI = Pick<HubClient, 'origin' | 'openRelayLease'>
export interface PageModifiers {
  ctrlKey: boolean
  metaKey: boolean
  altKey?: boolean
}

export interface OpenInTabOptions {
  source: TopicPageRequest
  deduplicationKey?: string
  modifiers?: PageModifiers
  safeToReload?: boolean
  /** A website explicitly requested a new tab; inherit its native security policy. */
  openerId?: string
}

export type OpenInTab = (options: OpenInTabOptions) => Promise<void>
export const TopicPageContext = createContext<OpenInTab | undefined>(undefined)

/** Resource identity excludes tickets and is scoped by topic by the tab owner. */
export function topicPageKey(source: TopicPageRequest): string {
  if (source.kind === 'port')
    return JSON.stringify([
      'port',
      source.request.port,
      source.request.scheme ?? 'auto',
      source.request.rewriteHost ?? 'default',
      source.path,
    ])
  const url = new URL(source.url)
  const pull =
    url.hostname === 'github.com' && /^\/([^/]+\/[^/]+)\/pull\/(\d+)(?:\/|$)/.exec(url.pathname)
  return pull ? `pr:${pull[1]?.toLowerCase()}#${pull[2]}` : `url:${url.href}`
}

function pageSource(source: TopicPageRequest): TopicPageRequest {
  if (source.kind !== 'url') return source
  const url = publicPageURL(source.url)
  const target = loopbackTarget(url)
  if (!target) return { ...source, url }
  const { path, ...request } = target
  return { kind: 'port', topicId: source.topicId, title: source.title, request, path }
}

/** Native addresses hide bootstrap tickets behind their intended destination. */
function destinationURL(raw: string): string {
  const url = new URL(raw)
  const target = url.searchParams.get('to')
  return url.pathname === '/__distributed/bootstrap' && target
    ? new URL(target, url.origin).href
    : url.href
}

function publicPageURL(raw: string): string {
  let url: URL
  try {
    url = new URL(raw)
    // Defend direct-page callers against privileged schemes and credential-bearing URLs.
    if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) {
      throw new Error('invalid public URL')
    }
  } catch {
    throw new Error('The page needs an absolute HTTP(S) URL without credentials')
  }
  return url.href
}

export async function openPageExternally(api: PageAPI, requested: TopicPageRequest): Promise<void> {
  const source = pageSource(requested)
  if (source.kind === 'url') {
    const url = publicPageURL(source.url)
    if (inDesktopShell()) return openThroughShell(url)
    const tab = window.open(url, '_blank')
    // Defend the web caller's popup policy, and never give the destination a hub opener.
    if (!tab) throw new Error('The browser blocked the new tab')
    tab.opener = null
    return
  }
  return openRelay(api, source.topicId, source.request, source.path)
}

export function useTopicPageOpener(api: PageAPI): OpenInTab {
  const open = useContext(TopicPageContext)
  return useCallback(
    (options) => (open ? open(options) : openPageExternally(api, options.source)),
    [api, open],
  )
}

export function useTopicPages(
  api: PageAPI,
  onSelect: (topicId: string, id: string) => void,
  onTrouble: (message: string) => void,
) {
  const browser = globalThis.distributedDesktop?.browser
  const [pages, setPages] = useState<TopicPage[]>([])
  const owned = useRef(new Map<string, TopicPage>())
  const opening = useRef(new Map<string, Promise<void>>())
  const callbacks = useRef({ onSelect, onTrouble })
  callbacks.current = { onSelect, onTrouble }
  const publish = useCallback(() => setPages([...owned.current.values()]), [])
  const release = useCallback(
    async (id: string) => {
      // Only the desktop caller has native pages to dispose.
      if (!browser) return
      await browser
        .dispose(id)
        .catch(() => callbacks.current.onTrouble('Could not dispose the browser page'))
    },
    [browser],
  )

  useEffect(() => {
    const entries = owned.current
    const unsubscribe = browser?.onState((state) => {
      const page = entries.get(state.id)
      // Native callbacks may arrive after a pending close or topic deletion.
      if (!page) return
      page.state = state
      publish()
    })
    return () => {
      unsubscribe?.()
      const closing = [...entries.values()]
      entries.clear()
      if (browser) {
        void browser
          .show(null)
          .catch(() => callbacks.current.onTrouble('Could not hide the browser page'))
        for (const page of closing) void release(page.id)
      }
    }
  }, [browser, publish, release])

  const createPage = useCallback(
    async (source: TopicPageRequest, id: string, deduplicationKey: string, openerId?: string) => {
      if (!browser) return
      const page: TopicPage = {
        id,
        source,
        deduplicationKey,
        ready: false,
        state: {
          id,
          title: source.title,
          url: '',
          loading: true,
          loaded: false,
          canGoBack: false,
          canGoForward: false,
        },
      }
      owned.current.set(id, page)
      publish()
      callbacks.current.onSelect(source.topicId, id)
      try {
        let url = source.kind === 'url' ? publicPageURL(source.url) : ''
        if (openerId) {
          const opener = owned.current.get(openerId)
          // A website event cannot create a tab after its owning opener was removed.
          if (!opener || opener.state.closed) throw new Error('The browser page was closed')
          if (source.kind !== 'url') url = new URL(source.path ?? '/', opener.state.url).href
        } else if (source.kind !== 'url') {
          const result = await api.openRelayLease(source.topicId, source.request)
          const bootstrap = new URL(result.bootstrapUrl)
          if (source.path) bootstrap.searchParams.set('to', source.path)
          url = bootstrap.href
        }
        page.expectedURL = destinationURL(url)
        // The client has no cancellation argument. Closing reserves a tombstone by
        // removing ownership; an eventual API answer cannot create a native view.
        if (owned.current.get(id) !== page) throw new Error('The browser page was closed')
        const state = await browser.create({
          id,
          title: source.title,
          url,
          ...(openerId ? { openerId } : source.kind === 'url' ? { kind: 'public' as const } : {}),
        })
        if (owned.current.get(id) !== page) {
          await release(id)
          throw new Error('The browser page was closed')
        }
        page.ready = true
        // onState can arrive before the invoke reply. Preserve the newer event.
        if (page.state.url === '') page.state = state
      } catch {
        // API/IPC errors may contain a ticket; only trusted shell text is rendered.
        if (owned.current.get(id) !== page) throw new Error('The browser page was closed')
        const message = 'The page could not open. Close the tab and try again.'
        page.state = {
          ...page.state,
          loading: false,
          error: message,
        }
        publish()
        throw new Error(message)
      }
      publish()
    },
    [api, browser, publish, release],
  )

  const openInTab = useCallback<OpenInTab>(
    async ({ source: requested, deduplicationKey, modifiers, safeToReload = false, openerId }) => {
      // External gestures and web callers must reserve their popup before any API await.
      if (!browser || modifiers?.ctrlKey || modifiers?.metaKey)
        return openPageExternally(api, requested)
      const source = pageSource(requested)
      const key = openerId
        ? `website:${crypto.randomUUID()}`
        : (deduplicationKey ?? topicPageKey(source))
      const matching = [...owned.current.values()].find((page) => {
        if (page.source.topicId !== source.topicId || page.deduplicationKey !== key) return false
        // Pending creations share one owner; finished failures or navigated pages do not.
        if (opening.current.has(page.id)) return true
        return (
          page.ready &&
          page.state.loaded &&
          !page.state.closed &&
          !page.state.loading &&
          !page.state.error &&
          page.expectedURL === page.state.url &&
          (source.kind !== 'url' || source.url === page.expectedURL)
        )
      })
      if (matching) {
        callbacks.current.onSelect(source.topicId, matching.id)
        const pending = opening.current.get(matching.id)
        if (pending) return pending
        if (safeToReload) await browser.command(matching.id, 'reload')
        return
      }
      const id = crypto.randomUUID()
      const pending = createPage(source, id, key, openerId)
      opening.current.set(id, pending)
      try {
        await pending
      } finally {
        opening.current.delete(id)
      }
    },
    [api, browser, createPage],
  )

  useEffect(
    () =>
      browser?.onNewWindow(({ openerId, url }) => {
        const opener = owned.current.get(openerId)
        // Ignore late native events after close, topic deletion or profile teardown.
        if (!opener || opener.state.closed) return
        const address = new URL(url)
        const source: TopicPageRequest =
          opener.source.kind === 'url'
            ? { ...opener.source, url }
            : { ...opener.source, path: address.pathname + address.search + address.hash }
        void openInTab({ source, openerId }).catch(() =>
          callbacks.current.onTrouble('Could not open the browser page'),
        )
      }),
    [browser, openInTab],
  )

  const close = useCallback(
    async (id: string) => {
      const page = owned.current.get(id)
      if (!page) return true // The native caller may already have closed this id.
      if (page.ready && browser && !page.state.closed && !(await browser.close(id))) return false
      owned.current.delete(id)
      publish()
      return true
    },
    [browser, publish],
  )

  const retain = useCallback(
    (topicIds: Set<string>) => {
      for (const page of owned.current.values()) {
        if (topicIds.has(page.source.topicId)) continue
        owned.current.delete(page.id)
        void release(page.id)
      }
      publish()
    },
    [publish, release],
  )

  return { pages, openInTab, close, retain }
}
