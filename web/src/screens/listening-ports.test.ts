import { describe, expect, it } from 'vitest'
import type { TopicPort } from '../api/protocol.ts'
import { PORT_ICONS } from '../ui/file-icons/map.ts'
import { classify, groupPorts, hidden, type PortClass } from './listening-ports.ts'

function socket(overrides: Partial<TopicPort> = {}): TopicPort {
  return {
    port: 3000,
    protocol: 'tcp',
    address: '0.0.0.0',
    pid: 100,
    command: 'node server.js',
    cwd: '.',
    container: '',
    ...overrides,
  }
}

const proxy = (hostIp: string, hostPort: number, containerPort: number): string =>
  `/usr/bin/docker-proxy -proto tcp -host-ip ${hostIp} -host-port ${hostPort} -container-ip 172.18.0.2 -container-port ${containerPort} -use-listen-fd`

describe('classify', () => {
  // The command lines from a real sandboxed topic (pix, 2026-09-22), and the
  // shapes the runtimes' dev servers take.
  const cases: [string, string, PortClass][] = [
    ['/usr/bin/containerd', '', { kind: 'other', label: 'containerd', icon: 'console' }],
    [
      proxy('0.0.0.0', 8085, 1025),
      'mailpit',
      { kind: 'container', label: 'mailpit', icon: 'docker', target: 1025 },
    ],
    [
      proxy('::', 8085, 1025),
      'mailpit',
      { kind: 'container', label: 'mailpit', icon: 'docker', target: 1025 },
    ],
    [proxy('0.0.0.0', 5432, 5432), 'db', { kind: 'container', label: 'db', icon: 'docker' }],
    [proxy('0.0.0.0', 5432, 5432), '', { kind: 'container', label: 'docker', icon: 'docker' }],
    [
      'node --enable-source-maps /root/pix_id_g5_cloud/modules/backend-api/dist/main',
      '',
      { kind: 'runtime', label: 'node', icon: 'nodejs' },
    ],
    [
      'next-server (v16.3.4)',
      '',
      { kind: 'runtime', label: 'node', icon: 'nodejs', title: 'next-server', titleIcon: 'next' },
    ],
    [
      'node /w/web/node_modules/.bin/vite',
      '',
      { kind: 'runtime', label: 'node', icon: 'nodejs', title: 'vite', titleIcon: 'vite' },
    ],
    [
      'node /w/web/node_modules/storybook/bin/index.cjs dev -p 6006',
      '',
      {
        kind: 'runtime',
        label: 'node',
        icon: 'nodejs',
        title: 'storybook',
        titleIcon: 'storybook',
      },
    ],
    [
      'node /w/node_modules/@scope/dev/bin/cli.js',
      '',
      { kind: 'runtime', label: 'node', icon: 'nodejs', title: '@scope/dev' },
    ],
    ['node22 x.js', '', { kind: 'runtime', label: 'node', icon: 'nodejs' }],
    [
      '/w/.venv/bin/python3.12 /w/.venv/bin/uvicorn app:api',
      '',
      { kind: 'runtime', label: 'python', icon: 'python', title: 'uvicorn' },
    ],
    [
      'python -m flask run',
      '',
      { kind: 'runtime', label: 'python', icon: 'python', title: 'flask' },
    ],
    [
      'python3 manage.py runserver 0.0.0.0:8000',
      '',
      { kind: 'runtime', label: 'python', icon: 'python', title: 'runserver', titleIcon: 'django' },
    ],
    [
      'puma 6.4.2 (tcp://0.0.0.0:4000) [billing]',
      '',
      { kind: 'runtime', label: 'ruby', icon: 'ruby', title: 'puma' },
    ],
    [
      '/usr/lib/jvm/java-21/bin/java -jar x.jar',
      '',
      { kind: 'runtime', label: 'java', icon: 'java' },
    ],
    [
      '/tmp/go-build2750281/b001/exe/auth --port 7070',
      '',
      { kind: 'runtime', label: 'go', icon: 'go', title: 'go run' },
    ],
    [
      'nginx: master process /usr/sbin/nginx',
      '',
      { kind: 'server', label: 'nginx', icon: 'nginx' },
    ],
    [
      'redis-server 127.0.0.1:6379',
      '',
      { kind: 'server', label: 'redis-server', icon: 'database' },
    ],
    [
      '/usr/lib/postgresql/16/bin/postgres -D /var/lib/postgresql/16/main',
      '',
      { kind: 'server', label: 'postgres', icon: 'database' },
    ],
    ['php-fpm8.2 --nodaemonize', '', { kind: 'server', label: 'php-fpm', icon: 'php' }],
    [
      'php-fpm: master process (/etc/php/8.2/fpm/php-fpm.conf)',
      '',
      { kind: 'server', label: 'php-fpm', icon: 'php' },
    ],
    ['/usr/sbin/mysqld --user=mysql', '', { kind: 'server', label: 'mysqld', icon: 'database' }],
    ['mongod --bind_ip_all', '', { kind: 'server', label: 'mongod', icon: 'database' }],
    ['php -S 0.0.0.0:8080 -t public', '', { kind: 'runtime', label: 'php', icon: 'php' }],
    [
      'bun /w/node_modules/.bin/vite',
      '',
      { kind: 'runtime', label: 'bun', icon: 'bun', title: 'vite', titleIcon: 'vite' },
    ],
    ['deno run -A main.ts', '', { kind: 'runtime', label: 'deno', icon: 'deno' }],
    [
      'python3 -u -m uvicorn app:api',
      '',
      { kind: 'runtime', label: 'python', icon: 'python', title: 'uvicorn' },
    ],
    ['/w/bin/gateway --listen :9090', '', { kind: 'other', label: 'gateway', icon: 'console' }],
    // A name that only starts like a runtime's is not one.
    ['nodemon x.js', '', { kind: 'other', label: 'nodemon', icon: 'console' }],
    ['javac -d out', '', { kind: 'other', label: 'javac', icon: 'console' }],
    ['node_exporter', '', { kind: 'other', label: 'node_exporter', icon: 'console' }],
    ['constructor', '', { kind: 'other', label: 'constructor', icon: 'console' }],
    // The process was gone by the time the node looked it up.
    ['', '', { kind: 'other', label: '', icon: 'console' }],
  ]

  it.each(cases)('reads %j (container %j)', (command, container, expected) => {
    expect(classify({ command, container })).toEqual(expected)
  })

  it('only ever names an icon make icons copies', () => {
    for (const [command, container] of cases) {
      const badge = classify({ command, container })
      expect(PORT_ICONS).toContain(badge.icon)
      if (badge.titleIcon !== undefined) expect(PORT_ICONS).toContain(badge.titleIcon)
    }
  })
})

describe('hidden', () => {
  it('hides containerd on loopback', () => {
    expect(hidden({ address: '127.0.0.1', command: '/usr/bin/containerd' })).toBe(true)
    expect(hidden({ address: '::1', command: '/usr/bin/containerd' })).toBe(true)
  })

  it('keeps containerd reachable from outside, and anything else on loopback', () => {
    expect(hidden({ address: '0.0.0.0', command: '/usr/bin/containerd' })).toBe(false)
    expect(hidden({ address: '127.0.0.1', command: 'node server.js' })).toBe(false)
  })
})

describe('groupPorts', () => {
  it('merges the sockets of one port, sorted by port', () => {
    const v4 = socket({ port: 8085, command: proxy('0.0.0.0', 8085, 1025), container: 'mailpit' })
    const v6 = socket({
      port: 8085,
      protocol: 'tcp6',
      address: '::',
      pid: 101,
      command: proxy('::', 8085, 1025),
      container: 'mailpit',
    })
    const web = socket({ port: 3000, address: '127.0.0.1', cwd: 'web' })

    expect(groupPorts([v6, web, v4])).toEqual([
      {
        port: 3000,
        command: 'node server.js',
        cwd: 'web',
        container: '',
        families: ['localhost'],
        sockets: [web],
      },
      {
        port: 8085,
        command: proxy('::', 8085, 1025),
        cwd: '.',
        container: 'mailpit',
        families: ['IPv4', 'IPv6'],
        sockets: [v6, v4],
      },
    ])
  })

  it('names each family once, in a fixed order', () => {
    const [entry] = groupPorts([
      socket({ address: '::1', protocol: 'tcp6' }),
      socket({ address: '10.0.0.5' }),
      socket({ address: 'fe80::1', protocol: 'tcp6' }),
      socket({ address: '127.0.0.1' }),
    ])

    expect(entry?.families).toEqual(['IPv4', 'IPv6', 'localhost'])
  })

  it('answers nothing for no sockets', () => {
    expect(groupPorts([])).toEqual([])
  })
})
