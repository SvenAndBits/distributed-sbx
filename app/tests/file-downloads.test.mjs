import assert from 'node:assert/strict'
import { createHash, randomBytes } from 'node:crypto'
import { once } from 'node:events'
import { mkdtemp, readdir, readFile, rm, writeFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'

import { downloadReply, fileDownloadURL, saveDownloadResponse } from '../build/file-downloads.js'

test('file downloads use real HTTP and preserve binary bytes above the file-browser limit', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'distributed-file-downloads-'))
  const bytes = randomBytes(34 * 1024 * 1024)
  const expected = createHash('sha256').update(bytes).digest('hex')
  const server = createServer((_request, response) => {
    response.writeHead(200, {
      'content-type': 'application/octet-stream',
      'content-length': bytes.length,
    })
    response.end(bytes)
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  try {
    const address = server.address()
    assert.equal(typeof address, 'object')
    assert.notEqual(address, null)
    const url = `http://127.0.0.1:${address.port}/download.bin`
    const destination = join(directory, 'download.bin')
    await saveDownloadResponse(await fetch(url), destination)
    assert.equal(
      createHash('sha256')
        .update(await readFile(destination))
        .digest('hex'),
      expected,
    )
    assert.deepEqual(await readdir(directory), ['download.bin'])
  } finally {
    server.closeAllConnections()
    await new Promise((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
    await rm(directory, { recursive: true })
  }
})

test('failed streams retain the previous operator file and remove private staging', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'distributed-download-failure-'))
  const destination = join(directory, 'kept.txt')
  await writeFile(destination, 'keep me')
  let pulls = 0
  const stream = new ReadableStream({
    pull(controller) {
      if (pulls++ === 0) controller.enqueue(new TextEncoder().encode('partial'))
      else controller.error(new Error('connection lost'))
    },
  })
  try {
    await assert.rejects(saveDownloadResponse(new Response(stream), destination), /connection lost/)
    assert.equal(await readFile(destination, 'utf8'), 'keep me')
    assert.deepEqual(await readdir(directory), ['kept.txt'])
    await assert.rejects(downloadReply(new Response('x'.repeat(65537))), /exceeds/)
  } finally {
    await rm(directory, { recursive: true })
  }
})

test('file downloads refuse everything but hub media links', () => {
  for (const url of [
    'file:///etc/passwd',
    'https://hub.example/api/overview',
    'https://hub.example/api/topics/tpc_one/bundle',
  ]) {
    assert.throws(() => fileDownloadURL(url))
  }
})

test('file downloads allow hub media links without a query', () => {
  const token = 'a1'.repeat(32)
  const url = `https://hub.example/media/${token}`
  assert.equal(fileDownloadURL(url), url)
  for (const refused of [
    `https://hub.example/media/${token.slice(2)}`,
    `https://hub.example/media/${'A1'.repeat(32)}`,
    `https://hub.example/media/${'g1'.repeat(32)}`,
    `https://hub.example/media/${token}?disposition=inline`,
    `https://hub.example/media/${token}/extra`,
    `https://hub.example/media/${token}#hidden`,
    `https://user:secret@hub.example/media/${token}`,
  ]) {
    assert.throws(() => fileDownloadURL(refused), refused)
  }
})
