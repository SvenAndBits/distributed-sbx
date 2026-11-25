import type { ReactNode } from 'react'

import { type About, type Reach, SectionHeading } from '../ui/settings-row.tsx'

const SANDBOX = 'Sandboxed topics'

interface SettingSectionFacts {
  id: string
  label: string
  group: string
  reach: Reach
  about: About
}

/**
 * The Settings screen's sections, in order: the side navigation, each
 * heading's reach mark and each heading's ⓘ come from this one list.
 */
export const settingSections = [
  {
    id: 'hotkey-settings',
    label: 'Keyboard shortcuts',
    group: 'Interface',
    reach: 'browser',
    about: {
      text: 'Key bindings for hub actions. Stored in this browser profile, not on the hub.',
      docs: 'keyboard-shortcuts.md',
    },
  },
  {
    id: 'format-settings',
    label: 'Formats',
    group: 'Interface',
    reach: 'browser',
    about: {
      text: 'Date, time and number formats on hub screens. Stored on this device for this hub, not on the hub.',
      docs: 'formats.md',
    },
  },
  {
    id: 'file-preview-settings',
    label: 'File previews',
    group: 'Interface',
    reach: { sandbox: SANDBOX },
    about: {
      text: 'The instance-wide limit for previews that read a whole file. Streaming audio, video and ranged archive listings do not use this limit.',
    },
  },
  {
    id: 'terminal-settings',
    label: 'Terminal shell',
    group: 'Launch',
    reach: { sandbox: SANDBOX },
    about: {
      text: 'A new terminal opens the first enabled shell in this list that exists in the topic’s guest. sh is always last.',
      commands: [{ where: 'In a sandbox terminal', run: 'command -v fish zsh bash nu' }],
      docs: 'terminal-shells.md',
    },
  },
  {
    id: 'relay-settings',
    label: 'Relay',
    group: 'Network',
    reach: { sandbox: SANDBOX },
    about: {
      text: 'Serves topic ports on separate origins under the relay host. The host is part of hubd’s deployment configuration; Rewrite Host header sets the default for new leases.',
      commands: [{ where: 'On the hub machine', run: 'distributed-doctor check' }],
      docs: 'hub-configuration.md',
    },
  },
  {
    id: 'github-settings',
    label: 'GitHub connections',
    group: 'Account',
    reach: 'hub',
    about: {
      text: 'The PAT and OAuth connections hubd uses to list repositories and check SSH key registration. Topics do not receive these tokens.',
      docs: 'github-account.md',
    },
  },
  {
    id: 'gitlab-settings',
    label: 'GitLab connections',
    group: 'Account',
    reach: 'hub',
    about: {
      text: 'Named personal access tokens stored by hubd. Topics do not receive these tokens.',
      docs: 'gitlab-account.md',
    },
  },
  {
    id: 'fleet-key-settings',
    label: 'SSH keys',
    group: 'Account',
    reach: { sandbox: SANDBOX },
    about: {
      text: 'Encrypted SSH keys for Fleet machine access. Private keys remain in hubd.',
      docs: 'fleet.md',
    },
  },
  {
    id: 'google-settings',
    label: 'Google Cloud Platform (GCP) integration',
    group: 'Account',
    reach: { sandbox: SANDBOX },
    about: {
      text: 'The OAuth client hubd uses to issue short-lived GCP credentials to topics through distributed-vault.',
      commands: [
        { where: 'In a sandbox terminal', run: 'distributed-vault list' },
        {
          where: 'In a sandbox terminal',
          run: 'distributed-vault exec <profile> -- gcloud storage ls',
        },
      ],
      docs: 'google-connection.md',
    },
  },
  {
    id: 'ssh-settings',
    label: 'SSH keys and signing',
    group: 'Sandbox',
    reach: { sandbox: SANDBOX },
    about: {
      text: 'Encrypted SSH keys for GitHub authentication and commit signing. Topics get the keys on their next Restart.',
      commands: [
        { where: 'In a sandbox terminal', run: 'ssh -T git@github.com' },
        { where: 'In a sandbox terminal', run: 'git log --show-signature -1' },
      ],
      docs: 'ssh-access-signing.md',
    },
  },
  {
    id: 'image-settings',
    label: 'Registry credentials',
    group: 'Sandbox',
    reach: { sandbox: SANDBOX },
    about: {
      text: 'Read-only tokens the node uses to pull sandbox images. ghcr.io is required to list and pull the default sandbox image. The guest does not receive these tokens.',
      docs: 'registry-credentials.md',
    },
  },
  {
    id: 'storage-settings',
    label: 'Sandbox topic defaults',
    group: 'Sandbox',
    reach: { sandbox: SANDBOX },
    about: {
      text: 'Managed Docker and disk sizes a new topic starts with. Each topic keeps its own settings from creation; changing these defaults does not change existing topics.',
      commands: [{ where: 'In a sandbox terminal', run: 'journalctl -u docker' }],
      docs: 'sandbox-docker-storage.md',
    },
  },
  {
    id: 'diagnostics-settings',
    label: 'Sandbox diagnostics',
    group: 'Sandbox',
    reach: { sandbox: SANDBOX },
    about: {
      text: 'microVM runtime logs and once-per-second host-side resource samples of each sandbox, written on each node from the next sandbox start or reset. Samples are kept for 24 hours. Trace writes credentials unredacted.',
      docs: 'sandboxing.md',
    },
  },
] as const satisfies readonly SettingSectionFacts[]

export type SettingSection = (typeof settingSections)[number]['id']

/** A section's heading, from its entry in `settingSections`. */
export function SettingsHeading({ id, actions }: { id: SettingSection; actions?: ReactNode }) {
  const section: SettingSectionFacts | undefined = settingSections.find((entry) => entry.id === id)
  // Caller validation: `SettingSection` admits only ids in the table, but `find`
  // cannot show the compiler that the lookup succeeds.
  if (section === undefined) throw new Error(`no settings section ${id}`)
  return (
    <SectionHeading
      title={section.label}
      about={section.about}
      reach={section.reach}
      actions={actions}
    />
  )
}
