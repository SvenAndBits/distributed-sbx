import { describe, expect, it } from 'vitest'

import { opener, terminalKey } from './attachment.ts'

describe('what the pane opens its socket with', () => {
  it('asks for a ticket on the terminal it was built for, each time it is called', async () => {
    const asked: string[] = []
    const api = {
      terminalAttachUrl(nodeId: string, terminalId: string) {
        asked.push(`${nodeId}:${terminalId}`)

        return Promise.resolve(`ws://hub/attach/${nodeId}/terminals/${terminalId}`)
      },
    }

    const open = opener(api, 'nod_1', 'ter_1')
    expect(asked).toEqual([])

    await expect(open()).resolves.toBe('ws://hub/attach/nod_1/terminals/ter_1')
    await open()

    expect(asked).toEqual(['nod_1:ter_1', 'nod_1:ter_1'])
  })

  it('keys a terminal pane on its topic and its id', () => {
    expect(terminalKey({ topic: 'tpc_1', id: 'ter_1' })).toBe('tpc_1:ter_1')
    expect(terminalKey({ topic: 'tpc_2', id: 'ter_1' })).not.toBe(
      terminalKey({ topic: 'tpc_1', id: 'ter_1' }),
    )
  })
})
