import { useState } from 'react'

interface Roots {
  observed: string
  selected: string | undefined
  root: string
  history: string[]
}

/** Per-topic navigation, isolated by workspace. */
export function useFileRoots(
  identity: string,
  cwd: string,
  file: { path: string; root: string } | undefined,
  opened: readonly { root: string }[],
) {
  const [workspaces, setWorkspaces] = useState<Record<string, Roots>>({})
  const selected = file === undefined ? undefined : `${file.root}\0${file.path}`
  const previous = workspaces[identity]
  let root = previous?.root ?? cwd
  if (previous?.observed !== cwd) root = cwd
  if (selected !== previous?.selected && file !== undefined) root = file.root
  const history = [
    ...new Set([...(previous?.history ?? []), cwd, ...opened.map((f) => f.root), root]),
  ]
  const current = { observed: cwd, selected, root, history }
  if (
    previous === undefined ||
    previous.observed !== cwd ||
    previous.selected !== selected ||
    previous.history.length !== history.length
  ) {
    setWorkspaces({ ...workspaces, [identity]: current })
  }

  return {
    root,
    history,
    select: (next: string) =>
      setWorkspaces((held) => ({
        ...held,
        [identity]: { ...current, root: next, history: [...new Set([...history, next])] },
      })),
  }
}
