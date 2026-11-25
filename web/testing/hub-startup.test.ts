import { execFile } from 'node:child_process'
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { promisify } from 'node:util'
import { expect, test } from 'vitest'

test('startup timeout retains Go stacks and joins the failed fixture', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'hub-startup-diagnostics-'))
  try {
    const source = join(directory, 'main.go')
    const binary = join(directory, 'blocked-hub')
    const pidFile = join(directory, 'pid')
    await writeFile(
      source,
      `package main
import ("net"; "os"; "path/filepath"; "strconv")
func blockedStartup() {
 listener, err := net.Listen("tcp", "127.0.0.1:0")
 if err != nil { panic(err) }
 defer listener.Close()
 if err := os.WriteFile(filepath.Join(filepath.Dir(os.Args[0]), "pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil { panic(err) }
 if _, err := listener.Accept(); err != nil { panic(err) }
}
func main() { blockedStartup() }
`,
    )
    await promisify(execFile)('go', ['build', '-o', binary, source])
    // A separate Node process captures the inherited stderr descriptor, including
    // Go's runtime dump rather than a JavaScript simulation of signal handling.
    const { stdout, stderr } = await promisify(execFile)(process.execPath, [
      '--input-type=module',
      '-e',
      `import { runHub } from ${JSON.stringify(new URL('../e2e/hubd.ts', import.meta.url).href)};
try {
 await runHub(${JSON.stringify(binary)}, { dir: ${JSON.stringify(directory)} });
 throw new Error('Blocked fixture unexpectedly became ready');
} catch (error) {
 console.log(error.message);
}`,
    ])
    expect(stdout.trim()).toBe('the hub said nothing in time')
    expect(stderr).toContain('SIGQUIT')
    expect(stderr).toContain('goroutine 1')
    expect(stderr).toContain('main.blockedStartup')
    const pid = Number(await readFile(pidFile, 'utf8'))
    expect(pid).toBeGreaterThan(0)
    expect(() => process.kill(pid, 0)).toThrow(expect.objectContaining({ code: 'ESRCH' }))
  } finally {
    await rm(directory, { recursive: true, force: true })
  }
})
