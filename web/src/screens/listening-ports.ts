import type { TopicPort } from '../api/protocol.ts'

/**
 * What the Listening ports card makes of a topic's sockets: one entry per port
 * rather than one per socket, and a badge read off the holding process's
 * command line — exact names only, nothing guessed.
 */

/** Where a port can be reached from: any IPv4 or IPv6 address, or loopback only. */
export type Family = 'IPv4' | 'IPv6' | 'localhost'

/** Every socket on one port, with the identity of the first. */
export interface ListeningPort {
  port: number
  command: string
  cwd: string
  container: string
  /** In the order IPv4, IPv6, localhost; each once. */
  families: Family[]
  sockets: TopicPort[]
}

export type PortKind = 'container' | 'server' | 'runtime' | 'other'

/** The badge a port wears, and the process title beside it. */
export interface PortClass {
  kind: PortKind
  label: string
  /** A material-icon-theme name, one of `PORT_ICONS`. */
  icon: string
  title?: string
  titleIcon?: string
  /** The container's own port, when a published port maps to a different one. */
  target?: number
}

const FAMILY_ORDER: Family[] = ['IPv4', 'IPv6', 'localhost']

function loopback(address: string): boolean {
  return address === '::1' || address.startsWith('127.')
}

function family(address: string): Family {
  if (loopback(address)) return 'localhost'

  return address.includes(':') ? 'IPv6' : 'IPv4'
}

/**
 * One entry per port, sorted by port. Identity — command, cwd, container — is
 * the first socket's in the stream's order: the IPv4 and IPv6 sockets of one
 * port are, in practice, one process or one docker-proxy pair.
 */
export function groupPorts(ports: readonly TopicPort[]): ListeningPort[] {
  const byPort = new Map<number, ListeningPort>()
  for (const socket of ports) {
    const entry = byPort.get(socket.port)
    if (entry === undefined) {
      byPort.set(socket.port, {
        port: socket.port,
        command: socket.command,
        cwd: socket.cwd,
        container: socket.container,
        families: [family(socket.address)],
        sockets: [socket],
      })
      continue
    }
    entry.sockets.push(socket)
    const next = family(socket.address)
    if (!entry.families.includes(next)) {
      entry.families.push(next)
      entry.families.sort((a, b) => FAMILY_ORDER.indexOf(a) - FAMILY_ORDER.indexOf(b))
    }
  }

  return [...byPort.values()].sort((a, b) => a.port - b.port)
}

function words(command: string): string[] {
  return command.split(' ').filter((word) => word !== '')
}

function basename(path: string): string {
  return path.slice(path.lastIndexOf('/') + 1)
}

/** The program's own name, from the first word of its command line. */
function program(command: string): string {
  return basename(words(command)[0] ?? '')
}

/**
 * A socket the operator never started: the managed Docker's own plumbing
 * (observed `127.0.0.1:38203 /usr/bin/containerd` in a topic's guest).
 */
export function hidden(port: Pick<TopicPort, 'address' | 'command'>): boolean {
  return program(port.command) === 'containerd' && loopback(port.address)
}

/** `name` exactly, or followed by a version only: `python3.12`, `node22`. */
function isNamed(base: string, name: string): boolean {
  return base.startsWith(name) && /^[\d.]*$/.test(base.slice(name.length))
}

// Lookup tables are Maps: a program is named by whatever its operator chose,
// and a plain object would answer `constructor` from its prototype.

/** Servers run natively: name → icon. */
const SERVERS = new Map([
  ['postgres', 'database'],
  ['redis-server', 'database'],
  ['nginx', 'nginx'],
  ['mysqld', 'database'],
  ['mongod', 'database'],
  ['php-fpm', 'php'],
])

/** Language runtimes: name → icon. */
const RUNTIMES = new Map([
  ['node', 'nodejs'],
  ['bun', 'bun'],
  ['deno', 'deno'],
  ['python', 'python'],
  ['ruby', 'ruby'],
  ['java', 'java'],
  ['php', 'php'],
])

/** Programs that rename their own process: title → the runtime underneath, and its icon. */
const RENAMED = new Map<string, [string, string]>([
  ['next-server', ['node', 'nodejs']],
  ['puma', ['ruby', 'ruby']],
])

/** Process titles with an icon of their own. */
const FRAMEWORK_ICONS = new Map([
  ['next', 'next'],
  ['next-server', 'next'],
  ['vite', 'vite'],
  ['nuxt', 'nuxt'],
  ['astro', 'astro'],
  ['remix', 'remix'],
  ['svelte', 'svelte'],
  ['storybook', 'storybook'],
  ['webpack', 'webpack'],
  ['nodemon', 'nodemon'],
  ['django', 'django'],
  ['runserver', 'django'],
])

/** The table's entry for a program's name, as `[name, icon]`. */
function named(table: Map<string, string>, base: string): [string, string] | undefined {
  return [...table].find(([name]) => isNamed(base, name))
}

/** The package a `node_modules/` path belongs to, scope included. */
function nodePackage(path: string): string {
  const [first = '', second = ''] = path.split('/')

  return first.startsWith('@') ? `${first}/${second}` : first
}

/**
 * What a runtime is running, when its command line says: the package or the
 * venv tool its script lives in, the module after `-m`, or `runserver`. A plain
 * `node x.js` has no title — the cwd tells those apart.
 */
function runtimeTitle(args: readonly string[]): string | undefined {
  const at = args.findIndex((arg) => arg === '-m' || !arg.startsWith('-'))
  const arg = args[at]
  if (arg === undefined) return undefined
  if (arg === '-m') return args[at + 1]

  for (const marker of ['node_modules/.bin/', '.venv/bin/']) {
    const i = arg.lastIndexOf(marker)
    if (i >= 0) return nodePackage(arg.slice(i + marker.length))
  }
  const modules = arg.lastIndexOf('node_modules/')
  if (modules >= 0) return nodePackage(arg.slice(modules + 'node_modules/'.length))
  if (basename(arg) === 'manage.py' && args[at + 1] === 'runserver') return 'runserver'

  return undefined
}

function withTitle(badge: PortClass, title: string | undefined): PortClass {
  if (title === undefined) return badge
  const titleIcon = FRAMEWORK_ICONS.get(title)

  return titleIcon === undefined ? { ...badge, title } : { ...badge, title, titleIcon }
}

/** The flag's value in a docker-proxy command line. */
function flag(args: readonly string[], name: string): string | undefined {
  const i = args.indexOf(name)

  return i < 0 ? undefined : args[i + 1]
}

/** The badge for a port, from its command line alone. */
export function classify(port: Pick<TopicPort, 'command' | 'container'>): PortClass {
  const [first = '', ...args] = words(port.command)
  const base = basename(first)

  if (base === 'docker-proxy') {
    const badge: PortClass = {
      kind: 'container',
      label: port.container === '' ? 'docker' : port.container,
      icon: 'docker',
    }
    const target = flag(args, '-container-port')
    if (target === undefined || target === flag(args, '-host-port')) return badge

    return { ...badge, target: Number(target) }
  }

  // nginx and php-fpm rename their master `<name>: master process …`.
  const server = named(SERVERS, base.endsWith(':') ? base.slice(0, -1) : base)
  if (server !== undefined) return { kind: 'server', label: server[0], icon: server[1] }

  const language = named(RUNTIMES, base)
  if (language !== undefined) {
    return withTitle({ kind: 'runtime', label: language[0], icon: language[1] }, runtimeTitle(args))
  }

  const renamed = RENAMED.get(base)
  if (renamed !== undefined) {
    return withTitle({ kind: 'runtime', label: renamed[0], icon: renamed[1] }, base)
  }

  if (first.includes('/go-build') && first.includes('/exe/')) {
    return { kind: 'runtime', label: 'go', icon: 'go', title: 'go run' }
  }

  return { kind: 'other', label: base, icon: 'console' }
}
