import type { CSSProperties } from 'react'

/**
 * The shape of something that has not arrived: a dim block the size the thing
 * will be, pulsing so it reads as pending rather than empty.
 *
 * Sized by the caller, always, because the whole point is to hold the space
 * the content will take — a skeleton that is the wrong size moves the page
 * twice, once for it and once for what replaces it. Hidden from assistive
 * technology: the caller says what is loading in words, on the container.
 */
export function Skeleton({ className, style }: { className: string; style?: CSSProperties }) {
  return (
    <div
      aria-hidden="true"
      style={style}
      className={`animate-pulse rounded bg-wash-2 motion-reduce:animate-none ${className}`}
    />
  )
}
