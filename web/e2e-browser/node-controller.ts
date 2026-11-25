import { type ChildProcess, execFile, type SpawnOptions, spawn } from 'node:child_process'
import { once } from 'node:events'
import { appendFileSync, mkdirSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { join } from 'node:path'
import { promisify } from 'node:util'

import { stop, stopWithDiagnostics } from '../e2e/stop.ts'

interface ControlledNode {
  child?: ChildProcess
  busy: boolean
  launch: () => Promise<ChildProcess>
}

/** Own real node processes for the whole suite, including every restart. */
export async function startNodeController() {
  const children: ChildProcess[] = []
  const nodes = new Map<string, ControlledNode>()
  const pending = new Set<Promise<void>>()
  const diagnostics = new Map<ChildProcess, { stderr: Buffer[]; files: Set<string> }>()
  let closing = false
  let shutdown: Promise<void> | undefined

  function run<T>(action: () => Promise<T>): Promise<T> {
    // The caller cannot admit new work once teardown has begun draining it.
    if (closing) return Promise.reject(new Error('Node controller is stopping'))
    const result = action()
    // The original result carries errors to the caller. Teardown waits for
    // settlement, including failed spawns, before taking its child snapshot.
    const settled = result.then(
      () => {
        pending.delete(settled)
      },
      () => {
        pending.delete(settled)
      },
    )
    pending.add(settled)
    return result
  }

  const server = createServer((request, response) => {
    // Reject even requests whose headers arrive on an already-open connection
    // during teardown. The listener stays up while admitted operations drain.
    if (closing) {
      response.writeHead(503).end('Node controller is stopping')
      return
    }
    void run(async () => {
      const url = new URL(request.url ?? '/', 'http://localhost')
      const node = nodes.get(url.searchParams.get('name') ?? '')
      // Defend the test caller: control only named fixture nodes, via POST.
      if (request.method !== 'POST' || !node) throw new Error('Unknown node control request')
      // Reserve ownership before awaiting spawn/exit: two callers cannot both
      // start the same stopped node or signal it during a pending launch.
      if (node.busy) throw new Error('A node control operation is already pending')
      node.busy = true
      try {
        if (url.pathname === '/start') {
          // The caller must stop the current incarnation before starting another.
          if (node.child?.exitCode === null && node.child.signalCode === null)
            throw new Error('The node is already running')
          node.child = await node.launch()
        } else {
          const child = node.child
          // A failed initial launch has no child to signal.
          if (!child) throw new Error('The node has not started')
          if (url.pathname === '/diagnostics') {
            const directory = url.searchParams.get('directory')
            // Caller contract: failed-test artifacts must survive fixture directory removal.
            if (!directory) throw new Error('Node diagnostics require an artifact directory')
            const captured = diagnostics.get(child)
            if (!captured) throw new Error('The node has no captured process lifetime')
            // Omit arguments and environments: harness credentials may appear in either.
            const table = await promisify(execFile)('ps', ['-axo', 'pid,ppid,pgid,stat,etime,comm'])
            mkdirSync(directory, { recursive: true })
            const prefix = join(directory, `node-${child.pid}`)
            writeFileSync(
              `${prefix}-processes.txt`,
              `Node: ${node.child?.pid}\nCaptured: ${new Date().toISOString()}\n${table.stdout}`,
            )
            const log = `${prefix}-stderr.log`
            writeFileSync(log, Buffer.concat(captured.stderr))
            captured.files.add(log)
          } else if (url.pathname === '/stop') {
            // An exited child is already reaped; never wait for a second exit.
            if (child.exitCode !== null || child.signalCode !== null) return
            const exited = once(child, 'exit')
            child.kill('SIGKILL')
            await exited
          } else if (url.pathname === '/freeze' || url.pathname === '/thaw') {
            const signal = url.pathname === '/freeze' ? 'SIGSTOP' : 'SIGCONT'
            if (!child.kill(signal)) throw new Error(`Could not send ${signal} to the node`)
          } else throw new Error(`Unknown node control action: ${url.pathname}`)
        }
      } finally {
        node.busy = false
      }
    }).then(
      () => response.writeHead(204).end(),
      (error: unknown) => response.writeHead(500).end(String(error)),
    )
  })
  const listening = once(server, 'listening')
  server.listen(0, '127.0.0.1')
  await listening
  const address = server.address()
  // The caller needs the TCP listener's assigned port, never a pipe address.
  if (address === null || typeof address === 'string') throw new Error('no node control port')

  return {
    url: `http://127.0.0.1:${address.port}`,
    add(
      name: string,
      binary: string,
      args: string[],
      options: SpawnOptions,
    ): Promise<ChildProcess> {
      return run(async () => {
        // A caller cannot replace a node's launch definition while it is owned.
        if (nodes.has(name)) throw new Error(`Node ${name} is already registered`)
        const node: ControlledNode = {
          busy: true,
          launch: async () => {
            const child = spawn(binary, args, options)
            await once(child, 'spawn')
            // A failed spawn emits error, not exit. Only successfully spawned
            // children may reach stop(), and run() keeps teardown waiting here.
            children.push(child)
            const captured = { stderr: [] as Buffer[], files: new Set<string>() }
            diagnostics.set(child, captured)
            child.stderr?.on('data', (chunk: Buffer) => {
              captured.stderr.push(chunk)
              process.stderr.write(chunk)
              for (const file of captured.files) appendFileSync(file, chunk)
            })
            return child
          },
        }
        nodes.set(name, node)
        try {
          node.child = await node.launch()
          return node.child
        } finally {
          node.busy = false
        }
      })
    },
    stop(): Promise<void> {
      // Cleanup can be requested again after an initialization failure.
      if (shutdown) return shutdown
      closing = true
      shutdown = (async () => {
        await Promise.all(pending)
        await Promise.all(
          children.map(async (child) => {
            // Preserve normal node shutdown and its descendant cleanup. Only a
            // failed fixture still stuck after the existing grace period gets
            // SIGQUIT instead of SIGKILL, dumping Go stacks at final teardown.
            const closed =
              child.exitCode === null && child.signalCode === null
                ? once(child, 'close')
                : undefined
            await (diagnostics.get(child)?.files.size ? stopWithDiagnostics(child) : stop(child))
            await closed // stderr must reach its artifact before fixture removal.
          }),
        )
        const closed = once(server, 'close')
        server.close()
        server.closeAllConnections()
        await closed
      })()
      return shutdown
    },
  }
}
