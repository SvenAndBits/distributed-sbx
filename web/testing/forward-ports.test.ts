import { createServer, type Server } from 'node:net'
import { expect, test } from 'vitest'
import { reserveForwardPorts } from './forward-ports.ts'

function listen(server: Server, port: number): Promise<void> {
  return new Promise((resolve, reject) => {
    server.once('error', reject)
    server.listen(port, '127.0.0.1', resolve)
  })
}

test('holds distinct SSH and API ports until both are released', async () => {
  const ports = await reserveForwardPorts()
  try {
    expect(ports.sshPort).not.toBe(ports.apiPort)
    for (const port of [ports.sshPort, ports.apiPort]) {
      await expect(listen(createServer(), port)).rejects.toMatchObject({ code: 'EADDRINUSE' })
    }
  } finally {
    await ports.release()
  }
  await ports.release()
})
