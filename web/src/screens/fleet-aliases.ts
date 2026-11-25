/** Quote aliases that would otherwise be split or interpreted as quoted fields. */
export function formatFleetAliases(aliases: string[]): string {
  return aliases
    .map((alias) => (/[",]/.test(alias) ? `"${alias.replaceAll('"', '""')}"` : alias))
    .join(', ')
}

/** Read one comma-separated line, retaining commas and quotes inside quoted aliases. */
export function parseFleetAliases(input: string): string[] {
  if (input.trim() === '') return []
  const aliases: string[] = []
  let index = 0
  while (index <= input.length) {
    let value = ''
    while (input[index] === ' ') index++
    if (input[index] === '"') {
      index++
      let closed = false
      while (index < input.length) {
        if (input[index] !== '"') value += input[index++]
        else if (input[index + 1] === '"') {
          value += '"'
          index += 2
        } else {
          closed = true
          index++
          break
        }
      }
      // Caller validation: quoted aliases must end before the next separator.
      if (!closed) throw new Error('Quoted aliases must end with a closing quote')
      while (input[index] === ' ') index++
      // Caller validation: text after a closing quote would make the alias ambiguous.
      if (index < input.length && input[index] !== ',')
        throw new Error('Quoted aliases must be followed by a comma or the end of the list')
    } else {
      while (index < input.length && input[index] !== ',') value += input[index++]
    }
    aliases.push(value.trim())
    if (index >= input.length) break
    index++
  }
  return aliases
}
