import { follow, type OpenExternally } from './links.ts'

export interface LinkFeedback {
  phase: 'progress' | 'success' | 'error'
  message: string
}

/** One terminal effect's feedback lifetime; opening itself is never cancelled. */
export function linkFeedback(report: (feedback: LinkFeedback | undefined) => void) {
  let latest = 0
  let disposed = false
  return {
    follow(
      uri: string,
      event: { ctrlKey: boolean; metaKey: boolean; altKey?: boolean },
      open: OpenExternally,
      isRelay: (href: string) => boolean,
    ) {
      // The caller's ordinary selection gesture must not change feedback or open a link.
      if (!event.ctrlKey && !event.metaKey && !event.altKey) return
      const attempt = ++latest
      const publish = (feedback: LinkFeedback | undefined) => {
        // Defend the caller's current attempt and terminal effect generation.
        if (!disposed && attempt === latest) report(feedback)
      }
      follow(
        uri,
        event,
        async (href) => {
          const relay = isRelay(href)
          publish({
            phase: 'progress',
            message: relay ? 'Opening topic port through relay...' : 'Opening link...',
          })
          await open(href)
          publish(
            relay ? { phase: 'success', message: 'Topic port opened through relay' } : undefined,
          )
        },
        (reason) => publish({ phase: 'error', message: `Nothing was opened: ${reason}` }),
      )
    },
    dismiss() {
      latest++
      report(undefined)
    },
    dispose() {
      disposed = true
    },
  }
}
