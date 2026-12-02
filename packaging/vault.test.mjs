import assert from 'node:assert/strict'
import { execFile } from 'node:child_process'
import { copyFile, mkdtemp, readFile, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { promisify } from 'node:util'

const root = new URL('../', import.meta.url)
const execute = promisify(execFile)
const source = async (path) =>
  (await readFile(new URL(path, root), 'utf8')).replace(/\\\n\s*/g, ' ')

test('Fleet helpers ship with host releases and the protected guest layer', async () => {
  const make = await source('Makefile')
  assert.match(make, /go build[^\n]+-o bin\/distributed-fleet \.\/fleet\/cmd\/distributed-fleet/)
  const debs = await source('packaging/debs.sh')
  assert.match(debs, /-o "\$staged\/distributed-fleet" \.\/fleet\/cmd\/distributed-fleet/)
  const nfpm = await source('packaging/nfpm/node.yaml')
  assert.match(
    nfpm,
    /src: dist\/staged\/distributed-fleet\s+dst: \/usr\/bin\/distributed-fleet\s+file_info:\s+mode: 0755/,
  )
  const tar = await source('packaging/tarballs.sh')
  assert.match(tar, /-o "\$into\/distributed-fleet" \.\/fleet\/cmd\/distributed-fleet/)
  const brew = await source('packaging/homebrew/distributed-node.rb.in')
  assert.match(brew, /bin\.install_symlink libexec\/"distributed-fleet"/)
  const image = await source('packaging/guest-image.sh')
  assert.match(image, /-o "\$staging\/bin\/distributed-fleet" \.\/fleet\/cmd\/distributed-fleet/)
  assert.match(
    image,
    /-o "\$staging\/bin\/distributed-fleet-agent" \.\/daemon\/cmd\/distributed-fleet-agent/,
  )
  const verify = await source('packaging/guest-image-verify.sh')
  assert.match(verify, /for file in [^\n]*distributed-fleet-agent/)
  assert.match(verify, /for binary in [^\n]*distributed-fleet-agent/)
})

test('clean paired assets reach both guest architectures', async (t) => {
  const directory = await mkdtemp(join(tmpdir(), 'distributed-clean-paired-assets-'))
  t.after(() => rm(directory, { recursive: true, force: true }))
  const plugins = join(directory, 'plugins')
  const images = join(directory, 'images')
  const options = { cwd: fileURLToPath(root) }
  // An empty hand-in directory prevents a previous local build hiding a missing
  // asset prerequisite.
  await assert.rejects(
    execute('make', ['guest-image', `PLUGIN_DIR=${plugins}`, `GUEST_IMAGE_DIR=${images}`], options),
    (error) => {
      assert.equal(error.code, 2)
      assert.match(error.stdout, /opencode-login\/index.js is not there/)
      assert.doesNotMatch(error.stdout, /packaging\/guest-image.sh/)
      return true
    },
  )
  await execute('make', ['plugins', `PLUGIN_DIR=${plugins}`], options)
  const manifest = JSON.parse(
    await readFile(join(plugins, 'opencode-login', 'package.json'), 'utf8'),
  )
  assert.deepEqual(manifest.exports, { '.': './index.js' })
  for (const arch of ['amd64', 'arm64']) {
    await t.test(arch, async () => {
      await execute(
        'make',
        [
          'guest-image',
          `GUEST_GOARCH=${arch}`,
          `PLUGIN_DIR=${plugins}`,
          `GUEST_IMAGE_DIR=${images}`,
        ],
        options,
      )
      const image = join(images, `distributed-guest_linux_${arch}.img`)
      for (const member of [
        'opencode-login/index.js',
        'opencode-login/package.json',
        'opencode-login/THIRD_PARTY_NOTICES.txt',
      ]) {
        const extracted = join(directory, `${arch}-${member.replace('/', '-')}`)
        await execute(
          'debugfs',
          ['-R', `dump /share/distributed/${member} ${extracted}`, image],
          options,
        )
        assert.equal(
          await readFile(extracted, 'utf8'),
          await readFile(join(plugins, member), 'utf8'),
        )
      }
    })
  }
})

test('browser launch helper ships on the mounted guest layer', async () => {
  const guest = await source('packaging/guest-image.sh')
  assert.match(
    guest,
    /CGO_ENABLED=0 GOOS=linux GOARCH="\$arch"\s+go build[^\n]+-o "\$staging\/bin\/distributed-browser" \.\/daemon\/cmd\/distributed-browser/,
  )
  assert.match(guest, /chmod 0755[^\n]+"\$staging\/bin\/distributed-browser"/)
  const verify = await source('packaging/guest-image-verify.sh')
  assert.match(verify, /for file in [^\n]*distributed-browser/)
  assert.match(verify, /for binary in [^\n]*distributed-browser/)
  assert.match(verify, /distributed-browser\\ndistributed-fleet/)
})

// What every guide on the guest layer owes, whatever it is about: no sibling
// document, no image, no HTML, and no link that is not public HTTPS. A guest
// reads these without a network and from whatever base image it is on.
function guestReadableGuide(markdown) {
  assert.doesNotMatch(markdown, /!\[|^\s*\[[^\]]+\]:|\]\[|<\/?[a-z][^>]*>/im)
  for (const [, target] of markdown.matchAll(/\[[^\]]+\]\(([^)]+)\)/g)) {
    assert.equal(new URL(target).protocol, 'https:')
  }
}

function selfContainedGuide(markdown) {
  // The distributed copies have no sibling docs or images. Keep all help links
  // inline and public HTTPS, so that the contract is checkable without GitHub.
  guestReadableGuide(markdown)
  const links = [...markdown.matchAll(/\[[^\]]+\]\(([^)]+)\)/g)]
  assert.ok(links.length > 0, 'the guide includes public provisioning references')
  for (const [, target] of links) {
    const url = new URL(target)
    assert.equal(url.protocol, 'https:')
    assert.equal(url.username, '')
    assert.equal(url.password, '')
    assert.ok(
      ['cloud.google.com', 'developers.google.com', 'registry.terraform.io'].includes(url.hostname),
      `guide link must be public provider documentation: ${target}`,
    )
  }
}

test('the standalone Claude skill carries the exact self-contained canonical guide', async () => {
  const canonical = await readFile(new URL('docs/vault-configuration.md', root), 'utf8')
  const packaged = await readFile(
    new URL('plugins/distributed/skills/sandbox-config/vault-configuration.md', root),
    'utf8',
  )
  assert.equal(packaged, canonical)
  selfContainedGuide(packaged)
  const skill = await source('plugins/distributed/skills/sandbox-config/SKILL.md')
  const reference = await source('plugins/distributed/skills/sandbox-config/reference.md')
  for (const document of [skill, reference])
    assert.ok(document.includes('[vault-configuration.md](vault-configuration.md)'))
})

test('the finished guest image carries the readable guide and refuses missing, changed or private copies', async (t) => {
  const directory = await mkdtemp(join(tmpdir(), 'distributed-vault-guide-'))
  t.after(() => rm(directory, { recursive: true, force: true }))
  const options = { cwd: fileURLToPath(root) }
  const { stdout: architecture } = await execute('go', ['env', 'GOHOSTARCH'], options)
  const arch = architecture.trim()
  // Build the actual shared layer with a restrictive packager umask. No VM,
  // cloud API or fabricated binary is needed to prove its offline guide contract.
  await execute(
    'bash',
    [
      '-c',
      'umask 077; exec "$@"',
      'guest-guide-test',
      'make',
      'guest-image',
      `GUEST_IMAGE_DIR=${directory}`,
    ],
    options,
  )
  const image = join(directory, `distributed-guest_linux_${arch}.img`)
  const { stdout: packaged } = await execute(
    'debugfs',
    ['-R', 'cat /share/vault-configuration.md', image],
    options,
  )
  assert.equal(packaged, await readFile(new URL('docs/vault-configuration.md', root), 'utf8'))
  selfContainedGuide(packaged)

  // The second guide the prompts name, on the same layer and under the same
  // contract: a sandboxed terminal reads it without a network and whatever base
  // image it is on.
  const { stdout: builds } = await execute(
    'debugfs',
    ['-R', 'cat /share/sandbox-builds.md', image],
    options,
  )
  assert.equal(builds, await readFile(new URL('docs/sandbox-builds.md', root), 'utf8'))
  guestReadableGuide(builds)

  for (const name of [
    'opencode-login/index.js',
    'opencode-login/package.json',
    'opencode-login/THIRD_PARTY_NOTICES.txt',
  ]) {
    const extracted = join(directory, name.replace('/', '-'))
    await execute('debugfs', ['-R', `dump /share/distributed/${name} ${extracted}`, image], options)
    const plugins = process.env.PLUGIN_DIR ?? fileURLToPath(new URL('bin/share/distributed', root))
    assert.equal(await readFile(extracted, 'utf8'), await readFile(resolve(plugins, name), 'utf8'))
  }

  for (const [name, command, message] of [
    ['missing', 'rm /share/vault-configuration.md', /missing or differs/],
    ['missing-builds', 'rm /share/sandbox-builds.md', /missing or differs/],
    ['changed', 'set_inode_field /share/vault-configuration.md size 1', /missing or differs/],
    [
      'private-file',
      'set_inode_field /share/vault-configuration.md mode 0100600',
      /mode 0600, expected 0644/,
    ],
    ['private-directory', 'set_inode_field /share mode 040700', /mode 0700, expected 0755/],
    [
      'missing-login-plugin',
      'rm /share/distributed/opencode-login/index.js',
      /index.js is missing or differs/,
    ],
    [
      'missing-plugin-manifest',
      'rm /share/distributed/opencode-login/package.json',
      /package.json is missing or differs/,
    ],
    [
      'changed-plugin',
      'set_inode_field /share/distributed/opencode-login/index.js size 1',
      /index.js is missing or differs/,
    ],
    [
      'private-plugin',
      'set_inode_field /share/distributed/opencode-login/index.js mode 0100600',
      /mode 0600, expected 0644/,
    ],
    [
      'private-plugin-directory',
      'set_inode_field /share/distributed/opencode-login mode 040700',
      /mode 0700, expected 0755/,
    ],
    [
      'extra-plugin-member',
      'mkdir /share/distributed/opencode-login/extra',
      /other than the OpenCode bundles/,
    ],
    ['extra-plugin-package', 'mkdir /share/distributed/extra', /other than the OpenCode bundles/],
    ['missing-agent', 'rm /bin/distributed-ssh-agent', /distributed-ssh-agent.*expected 0755/],
    [
      'private-agent',
      'set_inode_field /bin/distributed-ssh-agent mode 0100700',
      /mode 0700, expected 0755/,
    ],
    ['extra-root-entry', 'mkdir /sneaked', /root holds something other than/],
  ]) {
    await t.test(name, async () => {
      const broken = join(directory, `${name}.img`)
      await copyFile(image, broken)
      await execute('debugfs', ['-w', '-R', command, broken], options)
      await assert.rejects(
        execute('bash', ['packaging/guest-image-verify.sh', broken, arch], options),
        (error) => {
          assert.equal(error.code, 1)
          assert.match(error.stderr, message)
          return true
        },
      )
    })
  }
})

test('each node distribution builds vault for its target and carries it on the host PATH', async () => {
  const deb = await source('packaging/debs.sh')
  assert.match(
    deb,
    /CGO_ENABLED=0 GOOS=linux GOARCH="\$arch"\s+go build[^\n]+-o "\$staged\/distributed-vault" \.\/vault\/cmd\/distributed-vault/,
  )
  const manifest = await source('packaging/nfpm/node.yaml')
  assert.match(
    manifest,
    /src: dist\/staged\/distributed-vault\s+dst: \/usr\/bin\/distributed-vault\s+file_info:\s+mode: 0755/,
  )

  const tar = await source('packaging/tarballs.sh')
  assert.match(tar, /linux\/amd64 linux\/arm64 darwin\/amd64 darwin\/arm64/)
  assert.match(
    tar,
    /stage_node_support\(\) \{[\s\S]*?CGO_ENABLED=0 GOOS="\$os" GOARCH="\$arch"\s+go build[^\n]+-o "\$into\/distributed-vault" \.\/vault\/cmd\/distributed-vault/,
  )
  // Sandbox and cross-compiled archives stage support; Intel macOS gets no node.
  assert.equal(tar.match(/stage_node_support "\$os" "\$arch" "\$staged"/g)?.length, 2)
  assert.match(
    tar,
    /if \[ "\$os\/\$arch\/\$name" = darwin\/amd64\/distributed-node \]; then\s+continue/,
  )
  assert.doesNotMatch(tar, /\[distributed-vault\]=/)

  const brew = await source('packaging/homebrew/distributed-node.rb.in')
  assert.match(brew, /libexec\.install "distributed-vault"/)
  assert.match(brew, /bin\.install_symlink libexec\/"distributed-vault"/)
  const make = await source('Makefile')
  assert.match(make, /go build[^\n]+-o bin\/distributed-vault \.\/vault\/cmd\/distributed-vault/)
})

test('the shared guest tool is static Linux on both shipped guest architectures', async () => {
  const build = await source('packaging/guest-image.sh')
  assert.match(
    build,
    /CGO_ENABLED=0 GOOS=linux GOARCH="\$arch"\s+go build[^\n]+-o "\$staging\/bin\/distributed-vault" \.\/vault\/cmd\/distributed-vault/,
  )
  assert.match(build, /chmod 0755[^\n]+"\$staging\/bin\/distributed-vault"/)
  assert.match(
    build,
    /CGO_ENABLED=0 GOOS=linux GOARCH="\$arch"\s+go build[^\n]+-o "\$staging\/bin\/distributed-ssh-agent" \.\/daemon\/cmd\/distributed-ssh-agent/,
  )
  // Docker's credential helper for guest pulls, on the same layer under the
  // filename the Docker CLI execs.
  assert.match(
    build,
    /CGO_ENABLED=0 GOOS=linux GOARCH="\$arch"\s+go build[^\n]+-o "\$staging\/bin\/docker-credential-distributed" \.\/vault\/cmd\/docker-credential-distributed/,
  )
  assert.match(build, /chmod 0755[^\n]*"\$staging\/bin\/docker-credential-distributed"/)
  const verify = await source('packaging/guest-image-verify.sh')
  assert.match(verify, /for file in [^\n]*distributed-vault/)
  assert.match(verify, /for binary in [^\n]*distributed-vault/)
  assert.match(verify, /for binary in [^\n]*distributed-ssh-agent/)
  assert.match(verify, /for file in [^\n]*docker-credential-distributed/)
  assert.match(verify, /for binary in [^\n]*docker-credential-distributed/)
  assert.match(
    verify,
    /distributed-ssh-agent\\ndistributed-vault\\ndocker-credential-distributed\\n/,
  )
  for (const field of ['got_os', 'got_arch', 'got_cgo'])
    assert.match(verify, new RegExp(`if \\[ "\\$${field}" !=`))
  // The Mac virtualizes arm64 Linux and must carry that same verified layer.
  const tar = await source('packaging/tarballs.sh')
  assert.match(tar, /"\$os" = darwin \] && \[ "\$arch" = arm64/)
  assert.match(tar, /image="\$guest_image\/distributed-guest_linux_\$arch\.img"/)
  assert.match(tar, /packaging\/guest-image-verify\.sh "\$image" "\$arch"/)
})

test('the hubd image context includes the shared file details parsers', async () => {
  const ignore = await source('.dockerignore')
  assert.match(ignore, /^!filedetails\/?$/m)
  const docker = await source('packaging/docker/hubd.Dockerfile')
  assert.match(docker, /^COPY filedetails\/ \.\/filedetails\/$/m)
})

test('the hubd image context includes the shared project identity package', async () => {
  const ignore = await source('.dockerignore')
  assert.match(ignore, /^!projectidentity\/?$/m)
  const docker = await source('packaging/docker/hubd.Dockerfile')
  assert.match(docker, /^COPY projectidentity\/ \.\/projectidentity\/$/m)
})

test('hubd image copies the project checkout package used by Docker cache controls', async () => {
  const ignore = await source('.dockerignore')
  assert.match(ignore, /^!daemon\/?$/m)
  const hub = await source('packaging/docker/hubd.Dockerfile')
  assert.match(hub, /^COPY daemon\/projects\/ \.\/daemon\/projects\/$/m)
})

test('container builds copy vault sources and install the CLI without cloud SDKs', async () => {
  const ignore = await source('.dockerignore')
  assert.match(ignore, /^!vault\/?$/m, 'the root build-context allowlist must include vault/')
  const build = await source('daemon/sandbox/opencodelogin/build.mjs')
  assert.match(build, /external:\s*\[[^\]]*['"]@opencode\/\*['"]/)
  const hub = await source('packaging/docker/hubd.Dockerfile')
  assert.match(hub, /COPY vault\/ \.\/vault\//)
  const guest = await source('packaging/sandbox-image/Dockerfile')
  assert.match(guest, /ENV PATH="\/opt\/distributed\/bin:\$\{PATH\}"/)
  const active = guest
    .split('\n')
    .filter((line) => !line.trimStart().startsWith('#'))
    .join('\n')
  assert.doesNotMatch(active, /gcloud|terraform|google-cloud-cli|google-cloud-sdk/i)
})
