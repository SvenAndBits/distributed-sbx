import { afterEach, beforeEach, describe, expect, it } from 'vitest'

import type { FileEntry } from '../api/protocol.ts'
import {
  arranged,
  baseName,
  childPath,
  commonAncestor,
  creationTrouble,
  humanSize,
  nameTrouble,
  ordered,
  parentPath,
  relativePath,
  type Sort,
} from './files.ts'
import { chooseFormats } from './format.ts'

const entry = (name: string, dir: boolean): FileEntry => ({
  name,
  dir,
  size: 0,
  modTime: '2026-08-09T12:00:00Z',
  symlink: false,
  ignored: false,
})

describe('creation paths', () => {
  it('accepts nested relative paths, dotfiles, Unicode, and extensionless names', () => {
    for (const path of [
      'notes.md',
      'docs/notes/today.md',
      '.config/tool',
      'notes/déjà vu',
      'Makefile',
    ]) {
      expect(creationTrouble(path, false)).toBeUndefined()
    }
    expect(creationTrouble('docs/archive/', true)).toBeUndefined()
  })
  it('refuses traversal, empty components and invisible names', () => {
    for (const path of [
      '',
      '/etc/file',
      '~/notes',
      '../file',
      'docs/../file',
      './file',
      'docs//file',
      'docs/ file',
      'docs/file ',
      'docs/\0file',
      'docs/file\n',
    ]) {
      expect(creationTrouble(path, false)).toBeDefined()
    }
    expect(creationTrouble('docs/', false)).toBeDefined()
  })
})

describe('childPath', () => {
  it('joins a directory and a name', () => {
    expect(childPath('/srv/work', 'notes.md')).toBe('/srv/work/notes.md')
  })

  it('does not double the slash under the filesystem root', () => {
    expect(childPath('/', 'srv')).toBe('/srv')
  })
})

describe('relativePath', () => {
  it('answers a nested path from inside the root', () => {
    expect(relativePath('/srv/work', '/srv/work/docs/inside.md')).toBe('docs/inside.md')
  })

  it('calls the root itself the current directory', () => {
    expect(relativePath('/srv/work', '/srv/work')).toBe('.')
  })

  it('ignores a trailing slash on either side', () => {
    expect(relativePath('/srv/work/', '/srv/work/notes.md')).toBe('notes.md')
    expect(relativePath('/srv/work', '/srv/work/')).toBe('.')
  })

  it('works under the filesystem root without doubling a slash', () => {
    expect(relativePath('/', '/etc/hosts')).toBe('etc/hosts')
    expect(relativePath('/', '/')).toBe('.')
  })

  it('does not mistake a sibling that shares the prefix for a child', () => {
    expect(relativePath('/srv/work', '/srv/workshop/tool.md')).toBe('/srv/workshop/tool.md')
  })

  it('keeps exotic names verbatim', () => {
    expect(relativePath('/srv/work', '/srv/work/a b/emoji 🎉.txt')).toBe('a b/emoji 🎉.txt')
  })

  it('answers a path outside the root absolutely', () => {
    expect(relativePath('/srv/work', '/etc/hosts')).toBe('/etc/hosts')
  })
})

describe('baseName', () => {
  it('answers the last segment', () => {
    expect(baseName('/srv/work/project')).toBe('project')
  })

  it('ignores a trailing slash', () => {
    expect(baseName('/srv/work/')).toBe('work')
  })

  it('calls the filesystem root by its only name', () => {
    expect(baseName('/')).toBe('/')
  })
})

describe('ordered', () => {
  it('puts directories first and keeps the name order within each half', () => {
    const listed = [
      entry('.envrc', false),
      entry('docs', true),
      entry('main.go', false),
      entry('web', true),
    ]

    expect(ordered(listed).map((one) => one.name)).toEqual(['docs', 'web', '.envrc', 'main.go'])
  })
})

describe('parentPath', () => {
  it('answers the directory an entry sits in', () => {
    expect(parentPath('/srv/work/docs/inside.md')).toBe('/srv/work/docs')
  })

  it('ignores a trailing slash', () => {
    expect(parentPath('/srv/work/docs/')).toBe('/srv/work')
  })

  it('answers the filesystem root as a path, not as an empty string', () => {
    expect(parentPath('/srv')).toBe('/')
    expect(parentPath('/')).toBe('/')
  })
})

describe('commonAncestor', () => {
  it('answers the directory a move across the two views is rooted at', () => {
    expect(commonAncestor('/srv/work/docs/inside.md', '/srv/work/papers')).toBe('/srv/work')
  })

  it('answers a directory that contains the other', () => {
    expect(commonAncestor('/srv/work/notes.md', '/srv/work')).toBe('/srv/work')
    expect(commonAncestor('/srv/work', '/srv/work/docs')).toBe('/srv/work')
  })

  it('answers the path itself when both are the same directory', () => {
    expect(commonAncestor('/srv/work', '/srv/work')).toBe('/srv/work')
  })

  it('compares components, not characters', () => {
    expect(commonAncestor('/srv/work/docs/inside.md', '/srv/work/docs-archive')).toBe('/srv/work')
  })

  it('ignores a trailing slash', () => {
    expect(commonAncestor('/srv/work/docs/', '/srv/work/papers/')).toBe('/srv/work')
  })

  it('falls back to the filesystem root when they share nothing else', () => {
    expect(commonAncestor('/srv/work/notes.md', '/home/tester/inbox')).toBe('/')
    expect(commonAncestor('/srv', '/home')).toBe('/')
    expect(commonAncestor('/srv/work/notes.md', '/')).toBe('/')
  })
})

describe('nameTrouble', () => {
  it('passes an ordinary name', () => {
    expect(nameTrouble('notes.md')).toBeUndefined()
    expect(nameTrouble('a folder with spaces')).toBeUndefined()
    expect(nameTrouble('.gitignore')).toBeUndefined()
    expect(nameTrouble('...')).toBeUndefined()
  })

  it('refuses an empty name, and one that is nothing but spaces', () => {
    expect(nameTrouble('')).toBe('A name is needed.')
    expect(nameTrouble('   ')).toBe('A name is needed.')
    expect(nameTrouble('\t')).toBe('A name is needed.')
  })

  // The filesystem takes these and nothing on screen shows the difference, so
  // the entry that came back would not be the one that was asked for.
  it('refuses a name that begins or ends with a space', () => {
    expect(nameTrouble(' notes.md')).toBe('A name cannot begin or end with a space.')
    expect(nameTrouble('notes.md ')).toBe('A name cannot begin or end with a space.')
    expect(nameTrouble('a name with spaces inside')).toBeUndefined()
  })

  it('refuses a separator, wherever it is', () => {
    expect(nameTrouble('docs/inside.md')).toBe('A name cannot contain \u201c/\u201d.')
    expect(nameTrouble('/absolute')).toBe('A name cannot contain \u201c/\u201d.')
    expect(nameTrouble('trailing/')).toBe('A name cannot contain \u201c/\u201d.')
  })

  it('refuses the two names every directory already has', () => {
    expect(nameTrouble('.')).toBe('\u201c.\u201d and \u201c..\u201d are not names.')
    expect(nameTrouble('..')).toBe('\u201c.\u201d and \u201c..\u201d are not names.')
  })
})

describe('a file size in words', () => {
  // The separators these sizes are written with, whatever the runner's locale.
  beforeEach(() => {
    chooseFormats({ date: 'system', time: 'system', number: 'comma-dot' })
  })
  afterEach(() => {
    chooseFormats({ date: 'system', time: 'system', number: 'system' })
  })

  it('counts bytes exactly while there are few enough to read', () => {
    expect(humanSize(0)).toBe('0 B')
    expect(humanSize(1)).toBe('1 B')
    expect(humanSize(1023)).toBe('1,023 B')
  })

  it('climbs a unit at 1024 of the one below', () => {
    expect(humanSize(1024)).toBe('1.0 KB')
    expect(humanSize(1024 * 1024)).toBe('1.0 MB')
    expect(humanSize(1024 ** 3)).toBe('1.0 GB')
    expect(humanSize(1024 ** 4)).toBe('1.0 TB')
  })

  it('stops at terabytes rather than inventing a bigger unit', () => {
    expect(humanSize(1024 ** 5)).toBe('1,024 TB')
  })

  it('shows one decimal below ten and none above it', () => {
    expect(humanSize(1536)).toBe('1.5 KB')
    expect(humanSize(9.9 * 1024)).toBe('9.9 KB')
    // Rounded before the comparison, so nothing is ever shown as "10.0".
    expect(humanSize(9.96 * 1024)).toBe('10 KB')
    expect(humanSize(319488)).toBe('312 KB')
  })

  it('rounds up into the next unit rather than saying 1024 of this one', () => {
    // A hair under a megabyte reads as 1024 KB, which is the honest rounding:
    // the number is still counted in kilobytes because it still is one.
    expect(humanSize(1024 * 1024 - 1)).toBe('1,024 KB')
  })
})

describe('arranged', () => {
  /** A listing in the node's own order — by name, directories mixed in. */
  const listed = [
    { ...entry('docs', true), modTime: '2026-08-01T00:00:00Z' },
    { ...entry('big.bin', false), size: 900, modTime: '2026-08-03T00:00:00Z' },
    { ...entry('notes.md', false), size: 12, modTime: '2026-08-09T00:00:00Z' },
    { ...entry('web', true), modTime: '2026-08-05T00:00:00Z' },
  ]
  const names = (sort: Sort) => arranged(listed, sort).map((one) => one.name)

  it("opens on the node's own name order, directories first", () => {
    expect(names({ column: 'name', descending: false })).toEqual([
      'docs',
      'web',
      'big.bin',
      'notes.md',
    ])
  })

  it('reverses each half by name rather than re-collating them', () => {
    expect(names({ column: 'name', descending: true })).toEqual([
      'web',
      'docs',
      'notes.md',
      'big.bin',
    ])
  })

  it('sorts the files by size and leaves the folders first, in name order', () => {
    expect(names({ column: 'size', descending: false })).toEqual([
      'docs',
      'web',
      'notes.md',
      'big.bin',
    ])
    // The folders are not what a size sort is sorting — their size cell is
    // blank — so reversing the column does not reverse them: `docs` is still
    // before `web`.
    expect(names({ column: 'size', descending: true })).toEqual([
      'docs',
      'web',
      'big.bin',
      'notes.md',
    ])
  })

  it('sorts the files by modification time and leaves the folders in name order', () => {
    // Same rule, and this is the column where it is least obvious: a folder
    // does carry a time, but it is the folder's own rather than the work in
    // it, so it is not what this column is about.
    expect(names({ column: 'modified', descending: false })).toEqual([
      'docs',
      'web',
      'big.bin',
      'notes.md',
    ])
    expect(names({ column: 'modified', descending: true })).toEqual([
      'docs',
      'web',
      'notes.md',
      'big.bin',
    ])
  })

  it('keeps the name order among files of the same size, either way round', () => {
    const tied = [
      { ...entry('a.txt', false), size: 5 },
      { ...entry('b.txt', false), size: 5 },
      { ...entry('c.txt', false), size: 99 },
    ]

    expect(arranged(tied, { column: 'size', descending: false }).map((one) => one.name)) //
      .toEqual(['a.txt', 'b.txt', 'c.txt'])
    // The two fives do not swap when the arrow flips: only the comparator is
    // reversed, not the list it produced.
    expect(arranged(tied, { column: 'size', descending: true }).map((one) => one.name)) //
      .toEqual(['c.txt', 'a.txt', 'b.txt'])
  })

  it('keeps the name order among files written in the same second', () => {
    const tied = [
      { ...entry('a.txt', false), modTime: '2026-08-09T12:00:00Z' },
      { ...entry('b.txt', false), modTime: '2026-08-09T12:00:00Z' },
      { ...entry('c.txt', false), modTime: '2026-08-10T12:00:00Z' },
    ]

    expect(arranged(tied, { column: 'modified', descending: false }).map((one) => one.name)) //
      .toEqual(['a.txt', 'b.txt', 'c.txt'])
    expect(arranged(tied, { column: 'modified', descending: true }).map((one) => one.name)) //
      .toEqual(['c.txt', 'a.txt', 'b.txt'])
  })

  it('sorts an entry the node could not time as the oldest there is', () => {
    const timeless = [{ ...entry('unknown.txt', false), modTime: '' }, listed[1] as FileEntry]

    expect(arranged(timeless, { column: 'modified', descending: false }).map((one) => one.name)) //
      .toEqual(['unknown.txt', 'big.bin'])
  })
})
