import type { ComponentProps } from 'react'

/**
 * A picture an operator uploaded, drawn.
 *
 * Every icon the hub keeps — a project's or a machine's — is a data
 * URI an operator chose, and one of them may be an SVG. The hub validates that
 * it is a data URI of a type it keeps and decodes the base64; it does not read
 * the picture. What makes an untrusted SVG inert is this element: an `<img>`
 * source neither runs script nor fetches a subresource, whatever the document
 * inside it says.
 *
 * So every icon goes through here. Drawing one inline — `dangerouslySetInnerHTML`,
 * or an `<svg>` built from the payload, which is what themeing a monochrome
 * glyph asks for — turns a stored picture into script on the hub's own origin,
 * and would need a real sanitizer first.
 */
export function StoredIcon({
  icon,
  alt = '',
  ...rest
}: { icon: string; alt?: string } & Omit<
  ComponentProps<'img'>,
  // `srcSet` is excluded because a browser prefers it to `src`: a caller
  // passing one would draw something other than the stored picture, and fetch
  // it. `dangerouslySetInnerHTML` because this element has no document inside.
  'src' | 'alt' | 'srcSet' | 'dangerouslySetInnerHTML'
>) {
  return <img src={icon} alt={alt} {...rest} />
}
