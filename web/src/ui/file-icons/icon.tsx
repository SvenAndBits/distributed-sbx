import { useTheme } from '../theme.ts'
import { iconFor } from './map.ts'

/**
 * The little picture beside a file's name, from the vendored SVG subset.
 *
 * Every SVG in this directory is bundled — the glob is resolved at build time,
 * so the bundle stays offline and the CSP never has to name another host.
 * Decorative, deliberately: the row's name is the accessible text, and a
 * reader that announced "typescript icon" before every file would be noise.
 */

const urls = import.meta.glob('./*.svg', {
  eager: true,
  query: '?url',
  import: 'default',
}) as Record<string, string>

export function FileIcon({
  name,
  dir,
  open,
  dimmed,
}: {
  name: string
  dir: boolean
  open?: boolean
  /** Faded to match a muted row — a gitignored entry's icon dims with its name. */
  dimmed?: boolean
}) {
  const icon = iconFor(name, dir, open)
  const src = urls[`./${icon}.svg`]
  // The map test proves every mapped icon has its file, so the only way to be
  // here is a build with the SVGs missing — worth failing loudly in dev, and
  // worth a name in the error.
  if (src === undefined) throw new Error(`no SVG for ${icon} — run make icons`)

  return (
    <img
      src={src}
      alt=""
      aria-hidden="true"
      // Named for the tests: the build may inline the SVG as a data URI, so
      // the src cannot be asserted on, and this can.
      data-icon={icon}
      className={dimmed ? 'size-4 shrink-0 opacity-50' : 'size-4 shrink-0'}
    />
  )
}

/**
 * An icon by its material-icon-theme name, for what is not a file: the
 * Listening ports card's badges and framework marks. On the light palette it
 * draws the package's `_light` twin where `make icons` copied one — the
 * default of those few is pale grey, drawn for a dark editor.
 */
export function NamedIcon({ icon }: { icon: string }) {
  const twin = `${icon}_light`
  const drawn = useTheme() === 'light' && urls[`./${twin}.svg`] !== undefined ? twin : icon
  const src = urls[`./${drawn}.svg`]
  // As in FileIcon: the map test proves every port icon has its file.
  if (src === undefined) throw new Error(`no SVG for ${drawn} — run make icons`)

  return (
    <img
      src={src}
      alt=""
      aria-hidden="true"
      // The file drawn, twin included: the src may be a data URI.
      data-icon={drawn}
      className="size-3 shrink-0"
    />
  )
}
