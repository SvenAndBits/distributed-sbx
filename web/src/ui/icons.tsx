import type { ReactNode } from 'react'

/** Lucide external-link: a page opened in the system browser. */
export function ExternalWindowIcon() {
  return (
    <Icon menu={false}>
      <path d="M15 3h6v6" />
      <path d="M10 14 21 3" />
      <path d="M21 14v5a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h6" />
    </Icon>
  )
}

/** Lucide globe: an embedded web page, distinct from the file browser. */
export function WebIcon() {
  return (
    <Icon menu={false}>
      <circle cx="12" cy="12" r="10" />
      <ellipse cx="12" cy="12" rx="4" ry="10" />
      <path d="M2 12h20" />
    </Icon>
  )
}

/** Lucide code: the developer tools for the page. */
export function CodeIcon() {
  return (
    <Icon menu={false}>
      <path d="m16 18 6-6-6-6" />
      <path d="m8 6-6 6 6 6" />
    </Icon>
  )
}

/**
 * Small menu glyphs copied from Lucide (ISC, `LICENSE.lucide`) rather than
 * adding a package for a handful of paths.
 */
function Icon({ children, menu = true }: { children: ReactNode; menu?: boolean }) {
  return (
    <svg
      viewBox="0 0 24 24"
      className="size-3.5 shrink-0"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      data-menu-icon={menu ? '' : undefined}
    >
      {children}
    </svg>
  )
}

/** Lucide box, the sandbox mark. */
export function SandboxIcon() {
  return (
    <Icon menu={false}>
      <path d="m21 8-9 5-9-5" />
      <path d="m3 8 9-5 9 5v8l-9 5-9-5Z" />
      <path d="M12 13v8" />
    </Icon>
  )
}

/** Lucide server, a machine. */
export function HostIcon() {
  return (
    <Icon menu={false}>
      <rect width="20" height="8" x="2" y="2" rx="2" ry="2" />
      <rect width="20" height="8" x="2" y="14" rx="2" ry="2" />
      <path d="M6 6h.01" />
      <path d="M6 18h.01" />
    </Icon>
  )
}

/**
 * Lucide star, in both states: an outline is a repository that could be a
 * favourite, a filled one is a favourite. The fill is the whole difference, so
 * it is the only thing the prop changes.
 */
export function StarIcon({ filled = false }: { filled?: boolean }) {
  return (
    <svg
      viewBox="0 0 24 24"
      className="size-3.5 shrink-0"
      fill={filled ? 'currentColor' : 'none'}
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d="M11.5 2.8a.5.5 0 0 1 1 0l2.3 4.7a2 2 0 0 0 1.6 1.1l5.1.8a.5.5 0 0 1 .3.9l-3.7 3.6a2 2 0 0 0-.6 1.9l.9 5.1a.5.5 0 0 1-.8.6l-4.6-2.4a2 2 0 0 0-2 0l-4.6 2.4a.5.5 0 0 1-.8-.6l.9-5.1a2 2 0 0 0-.6-1.9L2.2 10.3a.5.5 0 0 1 .3-.9l5.2-.8a2 2 0 0 0 1.6-1.1Z" />
    </svg>
  )
}

/** Lucide pencil. */
export function PencilIcon() {
  return (
    <Icon>
      <path d="M12 20h9" />
      <path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z" />
    </Icon>
  )
}

/** Lucide plus. */
export function PlusIcon() {
  return (
    <Icon>
      <path d="M5 12h14" />
      <path d="M12 5v14" />
    </Icon>
  )
}

/** Lucide download. */
export function ImportIcon() {
  return (
    <Icon>
      <path d="M12 3v12" />
      <path d="m7 10 5 5 5-5" />
      <path d="M5 21h14" />
    </Icon>
  )
}

/** Lucide circle-stop. */
export function StopTopicIcon() {
  return (
    <Icon>
      <circle cx="12" cy="12" r="10" />
      <rect x="9" y="9" width="6" height="6" rx="1" />
    </Icon>
  )
}

/** Lucide circle-check. */
export function CompleteIcon() {
  return (
    <Icon>
      <circle cx="12" cy="12" r="10" />
      <path d="m9 12 2 2 4-4" />
    </Icon>
  )
}

/** Lucide circle-play. */
export function StartIcon() {
  return (
    <Icon>
      <circle cx="12" cy="12" r="10" />
      <path d="M9 9.003a1 1 0 0 1 1.517-.859l4.997 2.997a1 1 0 0 1 0 1.718l-4.997 2.997A1 1 0 0 1 9 14.996z" />
    </Icon>
  )
}

/** Lucide archive. */
export function ArchiveIcon() {
  return (
    <Icon>
      <rect width="20" height="5" x="2" y="3" rx="1" />
      <path d="M4 8v11a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8" />
      <path d="M10 12h4" />
    </Icon>
  )
}

/** Lucide archive-restore. */
export function UnarchiveIcon() {
  return (
    <Icon>
      <rect width="20" height="5" x="2" y="3" rx="1" />
      <path d="M4 8v11a2 2 0 0 0 2 2h2" />
      <path d="M20 8v4" />
      <path d="m9 15 3-3 3 3" />
      <path d="M12 12v9" />
    </Icon>
  )
}

/** Lucide users: hub profile management. */
export function UsersIcon() {
  return (
    <Icon menu={false}>
      <path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2" />
      <circle cx="9" cy="7" r="4" />
      <path d="M22 21v-2a4 4 0 0 0-3-3.87M16 3.13a4 4 0 0 1 0 7.75" />
    </Icon>
  )
}

/** Lucide trash-2. */
export function DeleteIcon() {
  return (
    <Icon>
      <path d="M3 6h18" />
      <path d="M8 6V4h8v2" />
      <path d="m19 6-1 14H6L5 6" />
      <path d="M10 11v5" />
      <path d="M14 11v5" />
    </Icon>
  )
}

/** Lucide rotate-ccw. */
export function ResetIcon() {
  return (
    <Icon>
      <path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8" />
      <path d="M3 3v5h5" />
    </Icon>
  )
}

/** Lucide ban: a denied network destination. */
export function DeniedIcon() {
  return (
    <Icon menu={false}>
      <circle cx="12" cy="12" r="10" />
      <path d="m5 5 14 14" />
    </Icon>
  )
}

/** Lucide circle-x. */
export function StopIcon() {
  return (
    <Icon>
      <circle cx="12" cy="12" r="10" />
      <path d="m15 9-6 6" />
      <path d="m9 9 6 6" />
    </Icon>
  )
}

/** Lucide github: the repository, where it lives. */
export function GithubIcon() {
  return (
    <Icon menu={false}>
      <path d="M15 22v-4a4.8 4.8 0 0 0-1-3.5c3 0 6-2 6-5.5.08-1.25-.27-2.48-1-3.5.28-1.15.28-2.35 0-3.5 0 0-1 0-3 1.5-2.64-.5-5.36-.5-8 0C6 2 5 2 5 2c-.3 1.15-.3 2.35 0 3.5A5.403 5.403 0 0 0 4 9c0 3.5 3 5.5 6 5.5-.39.49-.68 1.05-.85 1.65-.17.6-.22 1.23-.15 1.85v4" />
      <path d="M9 18c-4.51 2-5-2-7-2" />
    </Icon>
  )
}

/** Lucide triangle-alert. */
export function WarningIcon() {
  return (
    <Icon>
      <path d="M10.29 3.86 1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0Z" />
      <path d="M12 9v4" />
      <path d="M12 17h.01" />
    </Icon>
  )
}

/** Lucide activity: the empty state of a card about what is running. */
export function ActivityIcon() {
  return (
    <Icon menu={false}>
      <path d="M22 12h-2.48a2 2 0 0 0-1.93 1.46l-2.35 8.36a.25.25 0 0 1-.48 0L9.24 2.18a.25.25 0 0 0-.48 0l-2.35 8.36A2 2 0 0 1 4.49 12H2" />
    </Icon>
  )
}

/** Lucide ethernet-port: the empty state of a card about what is listening. */
export function PortIcon() {
  return (
    <Icon menu={false}>
      <path d="m15 20 3-3h2a2 2 0 0 0 2-2V6a2 2 0 0 0-2-2H4a2 2 0 0 0-2 2v9a2 2 0 0 0 2 2h2l3 3z" />
      <path d="M6 8v1" />
      <path d="M10 8v1" />
      <path d="M14 8v1" />
      <path d="M18 8v1" />
    </Icon>
  )
}

/** Lucide upload: a bundle going into the hub. */
export function UploadIcon() {
  return (
    <Icon menu={false}>
      <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" />
      <path d="m17 8-5-5-5 5" />
      <path d="M12 3v12" />
    </Icon>
  )
}

/** Lucide copy: a passage taken off the screen. */
export function CopyIcon({ menu = false }: { menu?: boolean }) {
  return (
    <Icon menu={menu}>
      <rect width="14" height="14" x="8" y="8" rx="2" />
      <path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2" />
    </Icon>
  )
}

/** Lucide chevron-left. */
export function ChevronLeftIcon() {
  return (
    <Icon menu={false}>
      <path d="m15 18-6-6 6-6" />
    </Icon>
  )
}

/** Lucide chevron-right, and — rotated — the disclosure mark of a fold. */
export function ChevronRightIcon() {
  return (
    <Icon menu={false}>
      <path d="m9 18 6-6-6-6" />
    </Icon>
  )
}
