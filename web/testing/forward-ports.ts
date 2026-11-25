import { createServer, type Server } from 'node:net'

function close(server: Server): Promise<void> {
  return new Promise((resolve, reject) =>
    server.close((error) => (error ? reject(error) : resolve())),
  )
}

async function reserve(): Promise<{ port: number; server: Server }> {
  const server = createServer()
  await new Promise<void>((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', resolve)
  })
  const address = server.address()
  if (address === null || typeof address === 'string') {
    await close(server)
    throw new Error('a reserved TCP listener has no port')
  }
  return { port: address.port, server }
}

/** Hold both forward ports together; closing the first before choosing the second can reuse it. */
export async function reserveForwardPorts(): Promise<{
  sshPort: number
  apiPort: number
  release: () => Promise<void>
}> {
  const ssh = await reserve()
  let api: Awaited<ReturnType<typeof reserve>>
  try {
    api = await reserve()
  } catch (error) {
    await close(ssh.server)
    throw error
  }
  let released: Promise<void> | undefined
  return {
    sshPort: ssh.port,
    apiPort: api.port,
    release: () =>
      (released ??= Promise.all([close(ssh.server), close(api.server)]).then(() => {})),
  }
}
