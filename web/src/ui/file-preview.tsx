import { useEffect, useRef, useState } from 'react'
import type { FileArchiveDetails, FileDetails } from '../api/protocol.ts'
import type { MediaLinkResponse } from '../api/types.ts'
import { humanSize } from './files.ts'
import { Notice } from './notice.tsx'
import { PdfPages } from './pdf-preview.tsx'
import { Scrolled } from './scroll-area.tsx'
import { Skeleton } from './skeleton.tsx'

export type FilePreviewState =
  | { status: 'loading' }
  | { status: 'error'; error: string; size?: number }
  | { status: 'ready'; details: FileDetails; size: number; capBytes: number }

const imageTypes: Record<string, string> = {
  png: 'image/png',
  jpeg: 'image/jpeg',
  gif: 'image/gif',
  webp: 'image/webp',
  avif: 'image/avif',
  svg: 'image/svg+xml',
}

// Standard MediaError codes; network and aborted requests do not establish codec support.
const MEDIA_ERR_DECODE = 3
const MEDIA_ERR_SRC_NOT_SUPPORTED = 4

/** Previews working-tree files; the source owns authentication and limits. */
export function FilePreview({
  name,
  state,
  readImage,
  onRetry,
  wholeFileLimit,
  mediaLink,
  onPages,
}: {
  name: string
  state: FilePreviewState
  readImage: () => Promise<Blob>
  onRetry: () => void
  /** A source's whole-read limit, independent of the operator's preview cap. */
  wholeFileLimit?: number
  /** Mint an inline link; keep this callback stable for the selected file/version. */
  mediaLink?: () => Promise<MediaLinkResponse>
  /** A PDF's page count for the pane's header, `undefined` while none shows; keep it stable. */
  onPages?: (pages: number | undefined) => void
}) {
  const [viewport, setViewport] = useState<HTMLDivElement | null>(null)
  const ready = state.status === 'ready' ? state : undefined
  const facts =
    ready ??
    (state.status === 'error' && state.size !== undefined
      ? { size: state.size, details: { kind: 'other' as const, status: 'ready' as const } }
      : undefined)
  const details = ready?.details
  const mime = details?.kind === 'image' ? imageTypes[details.format ?? ''] : undefined
  // Current settings authorize the whole fetch, not a cached result's historical cap.
  const capped =
    ready !== undefined &&
    ((details?.kind === 'image' && ready.size > ready.capBytes) || details?.status === 'over_cap')
  const transferCapped =
    !capped &&
    ready !== undefined &&
    details?.kind === 'image' &&
    wholeFileLimit !== undefined &&
    ready.size > wholeFileLimit
  const displayImage = mime !== undefined && !capped && !transferCapped
  const [image, setImage] = useState<{ url: string; source: typeof state }>()
  const [imageError, setImageError] = useState<{ message: string; source: typeof state }>()
  useEffect(() => {
    if (!displayImage) return
    let live = true
    let url: string | undefined
    void readImage().then(
      (blob) => {
        if (!live) return
        // SVG is displayed only as an image document, never injected into HTML.
        url = URL.createObjectURL(new Blob([blob], { type: mime }))
        setImage({ url, source: state })
      },
      (error: Error) => {
        if (live) setImageError({ message: error.message, source: state })
      },
    )
    return () => {
      live = false
      if (url) URL.revokeObjectURL(url)
    }
  }, [displayImage, mime, readImage, state])

  const failure =
    state.status === 'error'
      ? state.error
      : imageError?.source === state
        ? imageError.message
        : undefined
  const fallback = capped
    ? details?.kind === 'archive'
      ? 'Archive listing exceeds preview cap'
      : 'Image preview exceeds preview cap'
    : transferCapped
      ? 'Image preview exceeds node transfer limit'
      : details?.kind === 'image'
        ? `${details.format?.toUpperCase()} preview is not supported`
        : details?.kind === 'audio' || details?.kind === 'video'
          ? 'Playback is not supported'
          : 'No preview for this file type'

  return (
    <Scrolled className="h-full" content="p-4" viewportRef={setViewport}>
      {state.status === 'loading' ? (
        <div className="grid gap-3" role="status" aria-label="Computing file details">
          <span className="font-mono text-2xs text-faint">Computing details…</span>
          <Skeleton className="h-52 w-full" />
          <Skeleton className="h-4 w-48" />
          <Skeleton className="h-4 w-36" />
        </div>
      ) : (
        <>
          {capped && ready ? (
            <Notice severity="warning">
              Preview cap exceeded · {humanSize(ready.size)} / {humanSize(ready.capBytes)}
            </Notice>
          ) : null}
          {transferCapped && ready && wholeFileLimit !== undefined ? (
            <Notice severity="warning">
              Image preview exceeds node transfer limit · {humanSize(ready.size)} /{' '}
              {humanSize(wholeFileLimit)}
            </Notice>
          ) : null}
          <div className="grid gap-5 pt-3 lg:grid-cols-[minmax(0,1fr)_15rem]">
            <div className="flex min-w-0 items-start justify-center">
              {failure !== undefined ? (
                <div className="flex h-80 w-full flex-col items-center justify-center gap-3 rounded border border-line bg-surface p-4 text-center">
                  <h3 className="text-sm font-medium">Could not preview file</h3>
                  <Notice severity="error">{failure}</Notice>
                  <button type="button" className="btn" onClick={onRetry}>
                    Retry
                  </button>
                </div>
              ) : displayImage ? (
                image?.source === state ? (
                  <img
                    src={image.url}
                    alt={name}
                    className="max-h-80 max-w-full object-contain"
                    onError={() =>
                      setImageError({ message: 'Could not display image', source: state })
                    }
                  />
                ) : (
                  <Skeleton className="h-80 w-full" aria-label="Loading image" />
                )
              ) : details?.kind === 'document' && details.format === 'pdf' && ready && mediaLink ? (
                // Range reads need no whole-file read, so the preview cap does not apply.
                <PdfPages
                  key={name}
                  mediaLink={mediaLink}
                  size={ready.size}
                  root={viewport}
                  onPages={onPages}
                  onRetry={onRetry}
                />
              ) : (details?.kind === 'audio' || details?.kind === 'video') && mediaLink ? (
                <MediaPlayer key={name} kind={details.kind} name={name} mediaLink={mediaLink} />
              ) : details?.archive && !capped ? (
                <ArchiveEntries archive={details.archive} format={details.format} />
              ) : (
                <div className="flex h-80 w-full items-center justify-center rounded border border-line bg-surface p-4 text-center">
                  <p role="status" className="text-sm text-dim">
                    {fallback}
                  </p>
                </div>
              )}
            </div>
            {facts ? (
              // The facts stay in view while a PDF's pages scroll past them.
              <div className="lg:sticky lg:top-0 lg:self-start">
                <h3 className="mb-3 text-sm font-medium">Details</h3>
                <Facts details={facts.details} size={facts.size} />
              </div>
            ) : null}
          </div>
        </>
      )}
    </Scrolled>
  )
}

function MediaPlayer({
  kind,
  name,
  mediaLink,
}: {
  kind: 'audio' | 'video'
  name: string
  mediaLink: () => Promise<MediaLinkResponse>
}) {
  const element = useRef<HTMLMediaElement>(null)
  const restore = useRef<{ time: number; paused: boolean } | undefined>(undefined)
  const [link, setLink] = useState<MediaLinkResponse>()
  const [failure, setFailure] = useState<string>()
  const [unsupported, setUnsupported] = useState(false)
  const [attempt, setAttempt] = useState(0)
  // biome-ignore lint/correctness/useExhaustiveDependencies: Retry renews the same file's link.
  useEffect(() => {
    let live = true
    let timer: ReturnType<typeof setTimeout>
    setFailure(undefined)
    setUnsupported(false)
    const refresh = async () => {
      try {
        const next = await mediaLink()
        // A late response must not replace a different file's player or schedule more work.
        if (!live) return
        const player = element.current
        // Initial loads have no position; refresh snapshots include interactions during minting.
        if (player?.getAttribute('src')) {
          restore.current = { time: player.currentTime, paused: player.paused }
        }
        setLink(next)
        timer = setTimeout(
          () => void refresh(),
          Math.max(0, Date.parse(next.expiresAt) - Date.now()),
        )
      } catch (error) {
        if (live) setFailure((error as Error).message)
      }
    }
    void refresh()
    return () => {
      live = false
      clearTimeout(timer)
    }
  }, [mediaLink, attempt])

  const Player = kind
  return (
    <div className="grid w-full gap-3">
      {failure && !link ? (
        <div className="flex h-80 w-full flex-col items-center justify-center gap-3 rounded border border-line bg-surface p-4">
          <h3 className="text-sm font-medium">Could not preview file</h3>
          <Notice severity="error">{failure}</Notice>
          <button type="button" className="btn" onClick={() => setAttempt((value) => value + 1)}>
            Retry
          </button>
        </div>
      ) : unsupported ? (
        <div className="flex h-80 w-full items-center justify-center rounded border border-line bg-surface p-4 text-center">
          <p role="status" className="text-sm text-dim">
            Playback is not supported
          </p>
        </div>
      ) : (
        <Player
          ref={(player) => {
            element.current = player
          }}
          aria-label={name}
          controls
          preload="metadata"
          className={
            kind === 'audio' ? 'mt-16 w-full' : 'max-h-80 w-full rounded border border-line bg-term'
          }
          playsInline
          src={link?.url}
          onError={(event) => {
            const error = event.currentTarget.error
            // Expiry renews authorization; only decoder/format failures establish unsupported playback.
            if (link && Date.parse(link.expiresAt) <= Date.now()) setAttempt((value) => value + 1)
            else if (
              error?.code === MEDIA_ERR_DECODE ||
              error?.code === MEDIA_ERR_SRC_NOT_SUPPORTED
            )
              setUnsupported(true)
            else setFailure(error?.message || 'Could not load media')
          }}
          onLoadedMetadata={() => {
            const player = element.current
            const position = restore.current
            if (!player || !position) return // Initial metadata has no prior playback state.
            restore.current = undefined
            player.currentTime = position.time
            if (!position.paused)
              void player.play().catch((error: Error) => setFailure(error.message))
          }}
        />
      )}
      {failure && link ? (
        <Notice severity="error">
          <div className="flex items-center justify-between gap-3">
            <span>{failure}</span>
            <button type="button" className="btn" onClick={() => setAttempt((value) => value + 1)}>
              Retry
            </button>
          </div>
        </Notice>
      ) : null}
    </div>
  )
}

function Facts({ details, size }: { details: FileDetails; size: number }) {
  const rows: [string, string][] = []
  const add = (label: string, value: string | number | undefined, suffix = '') => {
    // Missing optional parser facts are omitted, while meaningful zero values remain visible.
    if (value !== undefined) rows.push([label, `${value}${suffix}`])
  }
  add('Format', details.format?.toUpperCase())
  add('Size', humanSize(size))
  if (details.image) {
    const image = details.image
    add('Dimensions', `${image.width} × ${image.height} px`)
    add('Color model', image.colorModel)
    add('Bit depth', image.bitDepth, ' bits')
    const exif = image.exif
    if (exif) {
      add('Camera', [exif.make, exif.model].filter(Boolean).join(' ') || undefined)
      add('Lens', exif.lensModel)
      add('Software', exif.software)
      add('Taken', exif.dateTime)
      add('Orientation', exif.orientation)
      add('Exposure', exif.exposureTime, ' s')
      add('Aperture', exif.fNumber === undefined ? undefined : `f/${exif.fNumber}`)
      add('ISO', exif.iso)
      add('Focal length', exif.focalLength, ' mm')
      add('Latitude', exif.latitude)
      add('Longitude', exif.longitude)
    }
  }
  if (details.media) {
    const media = details.media
    add('Duration', media.duration, ' s')
    add(
      'Bitrate',
      details.media.bitRate === undefined ? undefined : details.media.bitRate / 1000,
      ' kb/s',
    )
    media.streams.forEach((stream, index) => {
      const kind = stream.kind === 'video' ? 'Video' : 'Audio'
      const repeated = media.streams.filter((one) => one.kind === stream.kind).length > 1
      const prefix = repeated ? `${kind} ${index + 1} · ` : ''
      add(`${prefix}${media.streams.length > 1 ? `${kind} codec` : 'Codec'}`, stream.codec)
      if (stream.width !== undefined && stream.height !== undefined)
        add(`${prefix}Dimensions`, `${stream.width} × ${stream.height} px`)
      // Show per-stream values only when they add facts beyond the container totals.
      if (stream.duration !== media.duration)
        add(`${prefix}${kind} duration`, stream.duration, ' s')
      if (stream.bitRate !== media.bitRate)
        add(
          `${prefix}${kind} bitrate`,
          stream.bitRate === undefined ? undefined : stream.bitRate / 1000,
          ' kb/s',
        )
      add(`${prefix}Frame rate`, stream.frameRate, ' fps')
      add(
        `${prefix}Sample rate`,
        stream.sampleRate === undefined ? undefined : stream.sampleRate / 1000,
        ' kHz',
      )
      add(`${prefix}Channels`, stream.channels)
      add(
        `${prefix}${media.streams.length > 1 ? `${kind} bit depth` : 'Bit depth'}`,
        stream.bitDepth,
        ' bits',
      )
    })
  }
  if (details.document) add('Version', details.document.version)
  if (details.archive) {
    add('Entries', details.archive.entries.length)
    add('Unpacked size', humanSize(details.archive.totalSize))
    add(
      'Compressed size',
      details.archive.compressedSize === undefined
        ? undefined
        : humanSize(details.archive.compressedSize),
    )
  }
  return (
    <dl className="grid grid-cols-[auto_1fr] gap-x-6 gap-y-2 font-mono text-2xs">
      {rows.map(([label, value]) => (
        <div key={label} className="contents">
          <dt className="text-faint">{label}</dt>
          <dd className="m-0 break-words text-ink-2">{value}</dd>
        </div>
      ))}
    </dl>
  )
}

function ArchiveEntries({ archive, format }: { archive: FileArchiveDetails; format?: string }) {
  const compressed =
    format === 'zip' ||
    archive.compressedSize !== undefined ||
    archive.entries.some((entry) => entry.compressedSize !== undefined)
  return (
    <Scrolled axis="both" className="h-80 w-full rounded border border-line">
      <table className="w-full whitespace-nowrap text-left font-mono text-2xs">
        <thead className="bg-surface text-faint">
          <tr>
            {['Name', 'Size', ...(compressed ? ['Compressed'] : []), 'Modified', 'Permissions'].map(
              (label) => (
                <th key={label} className="border-b border-line px-3 py-2 font-normal">
                  {label}
                </th>
              ),
            )}
          </tr>
        </thead>
        <tbody>
          {archive.entries.length === 0 ? (
            <tr>
              <td colSpan={compressed ? 5 : 4} className="px-3 py-8 text-center text-dim">
                Empty archive
              </td>
            </tr>
          ) : null}
          {archive.entries.map((entry, index) => (
            // biome-ignore lint/suspicious/noArrayIndexKey: Archives permit repeated names; this immutable, read-only listing never reorders entries.
            <tr key={`${index}:${entry.name}`} className="text-ink-2">
              <td className="border-b border-line px-3 py-2">{entry.name}</td>
              <td className="border-b border-line px-3 py-2 text-right">
                {entry.directory ? '—' : humanSize(entry.size)}
              </td>
              {compressed ? (
                <td className="border-b border-line px-3 py-2 text-right">
                  {entry.compressedSize === undefined ? '—' : humanSize(entry.compressedSize)}
                </td>
              ) : null}
              <td className="border-b border-line px-3 py-2">{entry.modifiedAt ?? '—'}</td>
              <td className="border-b border-line px-3 py-2">{entry.mode ?? '—'}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </Scrolled>
  )
}
