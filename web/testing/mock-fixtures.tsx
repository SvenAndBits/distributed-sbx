import { useState } from 'react'
import type { Mock } from '../mock/catalog.tsx'
import { Details, Field, Modal, OptionList } from '../src/ui/kit.tsx'
import { Notice } from '../src/ui/notice.tsx'

function TopicDialog({
  placement,
  state,
}: {
  placement: 'Host' | 'Sandbox'
  state: 'ready' | 'empty' | 'loading' | 'error'
}) {
  const [name, setName] = useState('Investigate SSH access')
  const [open, setOpen] = useState(true)
  const [project, setProject] = useState('distributed')
  return (
    <>
      <button type="button" className="btn" onClick={() => setOpen(true)}>
        New topic
      </button>
      {open && (
        <Modal
          title="New topic"
          subtitle={placement}
          onCancel={() => setOpen(false)}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setOpen(false)}>
                Cancel
              </button>
              <button type="button" className="btn btn-primary" disabled={state !== 'ready'}>
                Create topic
              </button>
            </>
          }
        >
          <Field label="Topic name">
            <input
              aria-label="Topic name"
              className="field"
              value={name}
              onChange={(event) => setName(event.target.value)}
            />
          </Field>
          <div className="mt-4">
            {state === 'ready' && (
              <OptionList
                name="Projects"
                chosen={project}
                onChoose={setProject}
                choices={[
                  { value: 'distributed', label: 'Distributed' },
                  { value: 'website', label: 'Website' },
                ]}
              />
            )}
            {state === 'empty' && <Notice severity="warning">No projects</Notice>}
            {state === 'loading' && <Notice severity="info">Loading projects</Notice>}
            {state === 'error' && (
              <Notice severity="error">Could not retrieve projects: node disconnected</Notice>
            )}
          </div>
          <div className="mt-4">
            <Details about="Project details" title="Distributed">
              <span>Distributed · main</span>
            </Details>
          </div>
        </Modal>
      )}
    </>
  )
}

function Removal() {
  const [open, setOpen] = useState(true)
  return (
    <>
      <button type="button" className="btn" onClick={() => setOpen(true)}>
        Remove machine
      </button>
      {open && (
        <Modal
          title="Remove machine"
          subtitle="Production"
          insists
          onCancel={() => setOpen(false)}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setOpen(false)}>
                Cancel
              </button>
              <button type="button" className="btn btn-danger" onClick={() => setOpen(false)}>
                Remove
              </button>
            </>
          }
        >
          <span>deploy@production.example.com</span>
        </Modal>
      )}
    </>
  )
}

export const mocks = [
  {
    id: 'new-topic',
    title: 'New topic dialog',
    scenes: (['Host', 'Sandbox'] as const).flatMap((placement) =>
      (['ready', 'empty', 'loading', 'error'] as const).map((state) => ({
        id: `${placement.toLowerCase()}-${state}`,
        name: `${placement} · ${{ ready: 'Projects', empty: 'No projects', loading: 'Loading projects', error: 'Project retrieval error' }[state]}`,
        render: () => <TopicDialog placement={placement} state={state} />,
      })),
    ),
  },
  {
    id: 'remove-machine',
    title: 'Remove machine',
    scenes: [{ id: 'confirmation', name: 'Confirmation', render: () => <Removal /> }],
  },
  {
    id: 'notices',
    title: 'Notices',
    scenes: [
      {
        id: 'connected',
        name: 'Connected',
        render: () => <Notice severity="info">Node connected</Notice>,
      },
      {
        id: 'disconnected',
        name: 'Disconnected',
        render: () => <Notice severity="error">Node disconnected</Notice>,
      },
    ],
  },
  ...['Project picker', 'Sandbox preparation', 'Storage settings', 'Fleet credentials'].map(
    (title) => ({
      id: title.toLowerCase().replaceAll(' ', '-'),
      title,
      scenes: [
        {
          id: 'ready',
          name: `${title} ready`,
          render: () => <Notice severity="info">Node connected</Notice>,
        },
      ],
    }),
  ),
] satisfies [Mock, Mock, Mock, ...Mock[]]
