/** The surviving neighbor in visual order, excluding the permanent dashboard tab. */
export function survivingTab(
  previous: string[],
  current: string[],
  closed: string,
): string | undefined {
  const at = previous.indexOf(closed)
  return [...previous.slice(0, at).reverse(), ...previous.slice(at + 1)].find((id) =>
    current.includes(id),
  )
}
