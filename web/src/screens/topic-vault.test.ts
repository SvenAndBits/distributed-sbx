import { describe, expect, it } from 'vitest'

import type { VaultConfig, VaultGrant, VaultProfile, VaultStatus } from '../api/types.ts'
import {
  applyVaultPicks,
  declaredSecrets,
  emptyVaultSelection,
  groupProfiles,
  groupSecrets,
  matchedRegistries,
  pickedKeys,
  pickerLanes,
  pickKey,
  pinnedSelection,
  profileSnapshot,
  recheckedSelection,
  registryCorrections,
  registryReadings,
  residualExpiry,
  sameProfile,
} from './topic-vault.tsx'

function profile(account = 'reader@project-one.iam.gserviceaccount.com'): VaultProfile {
  return {
    gcp: {
      serviceAccount: account,
      defaultProject: 'project-one',
      create: true,
      bindings: [{ role: 'roles/viewer', project: 'project-one' }],
    },
    network: { allow: ['Logging.Googleapis.com:0443', 'logging.googleapis.com:443'] },
    terraform: { output: 'infra/reader.tf' },
  }
}

function grant(over: Partial<VaultGrant> = {}): VaultGrant {
  return {
    id: 'grant-reader',
    kind: 'agent',
    name: 'reader',
    gcp: profile().gcp,
    network: profile().network,
    retired: false,
    ...over,
  }
}

function status(grants: VaultGrant[], over: Partial<VaultStatus> = {}): VaultStatus {
  return {
    revision: 3,
    accessEpoch: 1,
    enabled: true,
    archived: false,
    networkPending: false,
    grants,
    ...over,
  }
}

describe('runtime snapshots', () => {
  it('accepts empty Go maps and slices without inventing a grant or network destination', () => {
    expect(pinnedSelection(status([], { grants: null, enabled: false }))).toEqual(
      emptyVaultSelection(),
    )
    expect(
      pickerLanes(emptyVaultSelection(), { profiles: null, registries: null, secrets: null }),
    ).toEqual({ profiles: [], secrets: [] })
    expect(profileSnapshot({ ...profile(), network: { allow: null } }).network.allow).toEqual([])
  })
  it('pins only runtime identity and canonical network, independently of mutable config', () => {
    const config = profile()
    const pin = profileSnapshot(config)
    expect(pin).toEqual({
      gcp: {
        serviceAccount: 'reader@project-one.iam.gserviceaccount.com',
        defaultProject: 'project-one',
        create: false,
        bindings: [],
      },
      network: { allow: ['logging.googleapis.com:443'] },
      terraform: { output: '' },
    })
    config.gcp.serviceAccount = 'other@project-one.iam.gserviceaccount.com'
    config.network.allow?.push('storage.googleapis.com')
    expect(pin.gcp.serviceAccount).toBe('reader@project-one.iam.gserviceaccount.com')
    expect(pin.network.allow).toEqual(['logging.googleapis.com:443'])
  })

  it('compares runtime defaults and network rather than Terraform or list ordering', () => {
    const a = profile()
    const b = profileSnapshot(a)
    expect(sameProfile(a, b)).toBe(true)
    expect(sameProfile(a, { ...b, gcp: { ...b.gcp, defaultProject: 'project-two' } })).toBe(false)
    expect(sameProfile(a, { ...b, network: { allow: ['storage.googleapis.com'] } })).toBe(false)
  })

  it('reconstructs current pins and independent build approvals, excluding retired evidence', () => {
    const selection = pinnedSelection(
      status([
        grant(),
        grant({ id: 'old', name: 'old-reader', retired: true }),
        grant({ id: 'build', kind: 'build', name: undefined, host: 'us-docker.pkg.dev' }),
      ]),
    )
    expect(selection.profiles.map((p) => p.name)).toEqual(['reader'])
    const off = { ...selection, enabled: false }
    // The master switch does not change what is selected, only what it mints.
    expect(off.profiles).toEqual(selection.profiles)
    expect(off.registries).toEqual(selection.registries)
    expect(off.profiles[0]?.profile).toEqual(profileSnapshot(profile()))
  })

  it('carries guest pull access on a build pin, so an unrelated edit keeps it', () => {
    const selection = pinnedSelection(
      status([
        grant({
          id: 'guest-build',
          kind: 'build',
          name: undefined,
          host: 'europe-docker.pkg.dev',
          guest: true,
        }),
        grant({ id: 'node-build', kind: 'build', name: undefined, host: 'us-docker.pkg.dev' }),
      ]),
    )
    expect(selection.registries.map((r) => [r.host, r.guest])).toEqual([
      ['europe-docker.pkg.dev', true],
      ['us-docker.pkg.dev', false],
    ])
  })

  it('carries approved secrets forward so an unrelated edit does not withdraw them', () => {
    const selection = pinnedSelection(
      status([
        grant(),
        grant({
          id: 'secret',
          kind: 'secret',
          name: 'NPM_TOKEN',
          network: { allow: ['EUROPE-NPM.PKG.DEV:0443', 'europe-npm.pkg.dev:443'] },
        }),
        grant({ id: 'secret-old', kind: 'secret', name: 'OLD_TOKEN', retired: true }),
      ]),
    )
    expect(selection.secrets).toEqual([
      {
        name: 'NPM_TOKEN',
        gcp: {
          serviceAccount: 'reader@project-one.iam.gserviceaccount.com',
          defaultProject: 'project-one',
          create: false,
          bindings: [],
        },
        hosts: ['europe-npm.pkg.dev:443'],
      },
    ])
    expect(selection.profiles.map((p) => p.name)).toEqual(['reader'])
  })
})

describe('the two-lane picker', () => {
  const secret = {
    name: 'NPM_TOKEN',
    gcp: profile().gcp,
    hosts: ['europe-npm.pkg.dev:443'],
  }

  it('groups literal projects, sorts profiles and keeps an unset group distinct from its label', () => {
    const identities: [string, string][] = [
      ['zulu', 'project-one'],
      ['unset', ''],
      ['numeric', '123456'],
      ['label', 'No default project'],
      ['alpha', 'project-one'],
    ]
    const entries = identities.map(([name, defaultProject]) => ({
      name,
      profile: { ...profile(), gcp: { ...profile().gcp, defaultProject } },
    }))
    const groups = groupProfiles(entries)
    expect(groups.map((group) => [group.project, group.profiles.map((p) => p.name)])).toEqual([
      ['123456', ['numeric']],
      ['No default project', ['label']],
      ['project-one', ['alpha', 'zulu']],
      [undefined, ['unset']],
    ])
    expect(entries.map((p) => p.name)).toEqual(['zulu', 'unset', 'numeric', 'label', 'alpha'])
  })

  it('groups the injection lane by the same project rule', () => {
    expect(
      groupSecrets([
        { ...secret, name: 'B_TOKEN', gcp: { ...profile().gcp, defaultProject: '' } },
        { ...secret, name: 'A_TOKEN' },
      ]).map((group) => [group.project, group.secrets.map((row) => row.name)]),
    ).toEqual([
      ['project-one', ['A_TOKEN']],
      [undefined, ['B_TOKEN']],
    ])
  })

  it('offers what the project declares, as an approval would pin it', () => {
    const lanes = pickerLanes(emptyVaultSelection(), {
      profiles: { reader: profile() },
      registries: null,
      secrets: [{ ...secret, hosts: ['EUROPE-NPM.PKG.DEV:0443', 'europe-npm.pkg.dev:443'] }],
    })
    expect(lanes.profiles).toEqual([{ name: 'reader', profile: profileSnapshot(profile()) }])
    expect(lanes.secrets).toEqual([
      { name: 'NPM_TOKEN', gcp: profileSnapshot(profile()).gcp, hosts: ['europe-npm.pkg.dev:443'] },
    ])
  })

  it('keeps an approved identity on the screen after the project stops declaring it', () => {
    const selection = pinnedSelection(status([grant({ id: 'gone', name: 'gone' })]))
    const lanes = pickerLanes(selection, { profiles: null, registries: null, secrets: null })
    expect(lanes.profiles).toEqual(selection.profiles)
    // And clearing its box is the withdrawal.
    expect(
      applyVaultPicks(selection, { profiles: null, registries: null, secrets: null }, []).profiles,
    ).toEqual([])
  })

  it('shows the approved snapshot rather than a changed declaration', () => {
    const selection = pinnedSelection(status([grant()]))
    const replacement = profile('writer@project-one.iam.gserviceaccount.com')
    const config: VaultConfig = {
      profiles: { reader: replacement },
      registries: null,
      secrets: null,
    }
    expect(pickerLanes(selection, config).profiles).toEqual(selection.profiles)
    expect(applyVaultPicks(selection, config, pickedKeys(selection))).toEqual(selection)
  })

  it('approves exactly the checked rows on both lanes, and nothing a caller invents', () => {
    const config: VaultConfig = {
      profiles: { reader: profile() },
      registries: null,
      secrets: [secret],
    }
    const selection = { ...emptyVaultSelection(), enabled: true }
    expect(applyVaultPicks(selection, config, [])).toEqual(selection)
    const both = applyVaultPicks(selection, config, [
      pickKey('secret', 'NPM_TOKEN'),
      pickKey('profile', 'reader'),
      pickKey('profile', 'invented'),
    ])
    expect(both.profiles).toEqual([{ name: 'reader', profile: profileSnapshot(profile()) }])
    expect(both.secrets).toEqual(declaredSecrets(config))
    expect(pickedKeys(both)).toEqual(['profile:reader', 'secret:NPM_TOKEN'])
    // And unchecking one lane leaves the other where it was.
    expect(applyVaultPicks(both, config, [pickKey('secret', 'NPM_TOKEN')])).toEqual({
      ...both,
      profiles: [],
    })
  })

  it('rechecks selections by runtime identity, preserving unchanged choices only', () => {
    const original = profileSnapshot(profile())
    const selected = {
      ...emptyVaultSelection(),
      enabled: true,
      profiles: [
        { name: 'reader', profile: original },
        { name: 'unchanged', profile: original },
      ],
      secrets: [
        ...declaredSecrets({ profiles: null, registries: null, secrets: [secret] }),
        ...declaredSecrets({
          profiles: null,
          registries: null,
          secrets: [{ ...secret, name: 'GONE_TOKEN' }],
        }),
      ],
    }
    for (const replacement of [
      profile('other@example.test'),
      { ...original, network: { allow: ['storage.googleapis.com'] } },
    ]) {
      const probe = {
        integrations: {
          profiles: { reader: replacement, unchanged: original },
          registries: null,
          secrets: [secret],
        },
        registryHosts: [],
        registryDiscovery: null,
      }
      const rechecked = recheckedSelection(selected, probe)
      expect(rechecked.profiles.map((p) => p.name)).toEqual(['unchanged'])
      expect(rechecked.secrets.map((row) => row.name)).toEqual(['NPM_TOKEN'])
      expect(rechecked.enabled).toBe(true)
    }
    expect(
      recheckedSelection(selected, {
        integrations: { profiles: null, registries: null, secrets: null },
        registryHosts: [],
        registryDiscovery: null,
      }),
    ).toEqual(emptyVaultSelection())
  })

  it('starts unchecked on both lanes, even with the master on', () => {
    const selection = { ...emptyVaultSelection(), enabled: true }
    const config: VaultConfig = {
      profiles: { reader: profile() },
      registries: null,
      secrets: [secret],
    }
    const lanes = pickerLanes(selection, config)
    expect([lanes.profiles.length, lanes.secrets.length]).toEqual([1, 1])
    expect(pickedKeys(selection)).toEqual([])
    expect(
      recheckedSelection(selection, {
        integrations: config,
        registryHosts: [],
        registryDiscovery: null,
      }).secrets,
    ).toEqual([])
    expect(emptyVaultSelection()).toEqual({
      enabled: false,
      profiles: [],
      registries: [],
      secrets: [],
    })
  })
})

describe('registry matching', () => {
  it('approves only exact detected authorities, independently of the agent master', () => {
    const registry = {
      host: 'us-docker.pkg.dev:443',
      gcp: profile().gcp,
      guest: false,
      terraform: { output: 'infra/build.tf' },
    }
    const config = { profiles: null, registries: [registry], secrets: [] }
    expect(matchedRegistries(config, ['other.us-docker.pkg.dev:443', 'us-docker.pkg.dev'])).toEqual(
      [],
    )
    expect(matchedRegistries(config, ['US-DOCKER.PKG.DEV:0443'])).toEqual([
      { ...registry, gcp: profileSnapshot(profile()).gcp, terraform: { output: '' } },
    ])
    expect(matchedRegistries(config, null)).toEqual([])
    expect(
      matchedRegistries({ ...config, registries: [registry, registry], secrets: [] }, [
        'us-docker.pkg.dev:443',
      ]),
    ).toHaveLength(1)
    expect(
      matchedRegistries({ profiles: null, registries: null, secrets: null }, ['us-docker.pkg.dev']),
    ).toEqual([])
  })

  it('matches a mapping and a detected reference by any of Docker Hub\u2019s names', () => {
    const names = [
      'docker.io',
      'index.docker.io',
      'registry-1.docker.io',
      'registry.hub.docker.com',
    ]
    for (const mapped of names) {
      const registry = { host: mapped, gcp: profile().gcp, guest: true, terraform: { output: '' } }
      const config = { profiles: null, registries: [registry], secrets: [] }
      for (const detected of [...names, 'registry.hub.docker.com:443']) {
        expect(matchedRegistries(config, [detected])).toEqual([
          { ...registry, host: 'docker.io', gcp: profileSnapshot(profile()).gcp },
        ])
      }
      expect(matchedRegistries(config, ['us-docker.pkg.dev'])).toEqual([])
    }
  })
})

describe('the build integration reading', () => {
  const registry = {
    host: 'us-docker.pkg.dev:443',
    gcp: profile().gcp,
    guest: false,
    terraform: { output: 'infra/build.tf' },
  }
  const correction = {
    severity: 'warning' as const,
    code: 'undeclared_arg' as const,
    message: 'FROM references TAG without a global ARG declaration.',
    remediation: 'Declare ARG TAG before the first FROM instruction',
  }

  it('maps every detected authority once and marks the rest as unmapped', () => {
    const readings = registryReadings({
      integrations: { profiles: null, registries: [registry], secrets: [] },
      registryHosts: ['US-DOCKER.PKG.DEV:0443', 'us-docker.pkg.dev:443', 'ghcr.io'],
      registryDiscovery: { mode: 'dockerfile', dockerfile: 'Dockerfile', diagnostics: [] },
    })
    expect(readings).toEqual([
      {
        host: 'US-DOCKER.PKG.DEV:0443',
        serviceAccount: profile().gcp.serviceAccount,
        corrections: [],
      },
      { host: 'ghcr.io', serviceAccount: undefined, corrections: [] },
    ])
  })

  it('carries a correction on the row its reference names, and nowhere else', () => {
    const probe = {
      integrations: { profiles: null, registries: null, secrets: null },
      registryHosts: ['ghcr.io'],
      registryDiscovery: {
        mode: 'dockerfile' as const,
        dockerfile: 'Dockerfile',
        diagnostics: [
          { ...correction, reference: `GHCR.IO/acme/base:\${TAG}` },
          { ...correction, reference: `\${BASE_IMAGE}`, remediation: 'Set build.args.BASE_IMAGE' },
          { ...correction, reference: `alpine:\${TAG}`, remediation: 'Set build.args.TAG' },
          { ...correction, reference: `quay.io/acme/base:\${TAG}`, remediation: 'Declare ARG TAG' },
          {
            severity: 'info' as const,
            code: 'static_scan' as const,
            message: 'Static discovery lists resolved references only.',
          },
        ],
      },
    }
    expect(registryCorrections(probe)).toEqual([
      { host: 'ghcr.io', text: correction.remediation },
      // A first component the scanner could not expand, and Docker Hub's
      // implicit form, name no authority — the node's scan records none either.
      { host: undefined, text: 'Set build.args.BASE_IMAGE' },
      { host: undefined, text: 'Set build.args.TAG' },
      // A detected host is the only row there is: quay.io has none to carry it.
      { host: undefined, text: 'Declare ARG TAG' },
    ])
    expect(registryReadings(probe).map((reading) => reading.corrections)).toEqual([
      [correction.remediation],
    ])
  })

  it('reads no row where the node named no authority', () => {
    expect(registryCorrections(undefined)).toEqual([])
    expect(
      registryReadings({
        integrations: { profiles: null, registries: [registry], secrets: [] },
        registryHosts: null,
        registryDiscovery: null,
      }),
    ).toEqual([])
  })

  it('keeps one repeated correction once, on the row that carries it', () => {
    const repeated = { ...correction, reference: `ghcr.io/acme/base:\${TAG}` }
    const probe = {
      integrations: { profiles: null, registries: null, secrets: null },
      registryHosts: ['ghcr.io'],
      registryDiscovery: {
        mode: 'dockerfile' as const,
        dockerfile: 'Dockerfile',
        diagnostics: [repeated, { ...repeated, line: 9 }],
      },
    }
    expect(registryReadings(probe)[0]?.corrections).toEqual([correction.remediation])
  })
})

describe('broker-issued residual expiry', () => {
  const now = Date.parse('2026-09-11T12:00:00Z')
  const expiry = '2026-09-11T12:30:00Z'
  it('shows only known future expiry for a disabled, retired or archived grant', () => {
    const current = grant({ issuedUntil: expiry })
    expect(residualExpiry(status([current]), ['agent'], now)).toBeUndefined()
    expect(residualExpiry(status([current], { enabled: false }), ['agent'], now)).toBe(expiry)
    expect(residualExpiry(status([{ ...current, retired: true }]), ['agent'], now)).toBe(expiry)
    expect(residualExpiry(status([current], { archived: true }), ['agent'], now)).toBe(expiry)
    expect(
      residualExpiry(status([{ ...current, retired: true }]), ['agent'], Date.parse(expiry)),
    ).toBeUndefined()
    expect(residualExpiry(status([grant({ retired: true })]), ['agent'], now)).toBeUndefined()
  })

  it('keeps build issuance independent and selects the latest recorded expiry', () => {
    const build = grant({ kind: 'build', issuedUntil: expiry })
    expect(residualExpiry(status([build], { enabled: false }), ['build'], now)).toBeUndefined()
    expect(
      residualExpiry(
        status([
          grant({ retired: true, issuedUntil: expiry }),
          grant({ retired: true, issuedUntil: 'invalid' }),
          grant({ retired: true, issuedUntil: '2026-09-11T11:59:00Z' }),
        ]),
        ['agent'],
        now,
      ),
    ).toBe(expiry)
    expect(residualExpiry(status([{ ...build, retired: true }]), ['build'], now)).toBe(expiry)
  })

  it('reads the profiles and the injections as one integration', () => {
    const minted = grant({
      id: 'secret',
      kind: 'secret',
      name: 'NPM_TOKEN',
      retired: true,
      issuedUntil: expiry,
    })
    expect(residualExpiry(status([minted]), ['agent', 'secret'], now)).toBe(expiry)
    expect(residualExpiry(status([minted]), ['build'], now)).toBeUndefined()
  })
})

describe('injections', () => {
  const secret = {
    name: 'NPM_TOKEN',
    gcp: profile().gcp,
    hosts: ['EUROPE-NPM.PKG.DEV:0443', 'europe-npm.pkg.dev:443'],
  }

  it('offers every declared value once, canonically, with no detection to match', () => {
    const config: VaultConfig = { profiles: null, registries: null, secrets: [secret, secret] }
    expect(declaredSecrets(config)).toEqual([
      { name: 'NPM_TOKEN', gcp: profileSnapshot(profile()).gcp, hosts: ['europe-npm.pkg.dev:443'] },
    ])
    expect(declaredSecrets({ profiles: null, registries: null, secrets: null })).toEqual([])
  })

  it('reports a withdrawn or ungated injection\u2019s still-live token', () => {
    const now = Date.parse('2026-09-20T12:00:00Z')
    const expiry = '2026-09-20T12:30:00Z'
    const minted = grant({ id: 'secret', kind: 'secret', name: 'NPM_TOKEN', issuedUntil: expiry })
    expect(residualExpiry(status([minted]), ['secret'], now)).toBeUndefined()
    // The master switch gates the injections under it, so turning it off
    // strands whatever was already minted.
    expect(residualExpiry(status([minted], { enabled: false }), ['secret'], now)).toBe(expiry)
    expect(residualExpiry(status([{ ...minted, retired: true }]), ['secret'], now)).toBe(expiry)
    expect(residualExpiry(status([minted], { archived: true }), ['secret'], now)).toBe(expiry)
    expect(residualExpiry(status([{ ...minted, retired: true }]), ['build'], now)).toBeUndefined()
  })
})
