import { useEffect, useMemo, useState } from 'react'
import { Modal } from './kit.tsx'

/** Packaged documentation, available offline in the browser and desktop hub. */
export function GuideDialog({
  title,
  source,
  onClose,
}: {
  title: string
  source: string
  onClose: () => void
}) {
  const [html, setHTML] = useState('')
  const [failure, setFailure] = useState('')
  const content = useMemo(() => ({ __html: html }), [html])
  useEffect(() => {
    let live = true
    // DOMPurify needs the client's document, not Node-only module-import tests.
    void import('./markdown.ts')
      .then(({ renderMarkdown }) => {
        if (live) setHTML(renderMarkdown(source))
      })
      .catch((error: Error) => {
        if (live) setFailure(error.message)
      })
    return () => {
      live = false
    }
  }, [source])
  return (
    <Modal
      title={title}
      wide
      onCancel={onClose}
      footer={
        <button type="button" className="btn" onClick={onClose}>
          Close
        </button>
      }
    >
      {failure ? <p role="alert">{failure}</p> : null}
      <article
        className="markdown-body"
        aria-busy={html === '' && failure === ''}
        // biome-ignore lint/security/noDangerouslySetInnerHtml: sanitised by renderMarkdown
        dangerouslySetInnerHTML={content}
      />
    </Modal>
  )
}
