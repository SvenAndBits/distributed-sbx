import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'

const root = fileURLToPath(new URL('../../', import.meta.url))
const read = (path: string) => readFileSync(join(root, path), 'utf8')

describe('CI toolchain inputs', () => {
  it('keeps the native SSH proof on the pinned Terraform version', () => {
    const pinned = read('packaging/devbox/terraform/flake.nix').match(/version = "([\d.]+)";/)
    const fixture = read('e2e/ssh/terraform_vm.go').match(/terraformProofVersion = "([\d.]+)"/)
    expect(pinned).not.toBeNull()
    expect(fixture).not.toBeNull()
    expect(fixture?.[1]).toBe(pinned?.[1])
  })
})
