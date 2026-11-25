import type { RefObject } from 'react'
import { useEffect, useState } from 'react'

import type { HubClient } from '../api/client.ts'
import type { TopicLifecycle } from '../api/protocol.ts'
import { Field, Modal } from '../ui/kit.tsx'
import { Select } from '../ui/select.tsx'
import { Skeleton } from '../ui/skeleton.tsx'
import type { ImageChoice } from './new-topic.tsx'
import { LifecycleQuestion } from './operation-progress.tsx'

/**
 * Moving a sandboxed topic from one version of the combined default image to
 * another.
 *
 * Two pages rather than one dialog, because this is two questions and only the
 * second is dangerous: which version, and then whether the rebuild that applies
 * it is worth what it destroys. The second page is the rebuild question the `⋯`
 * menu already asks, told which version it is moving to — there is one hard
 * reset and one sentence about what it costs, and this only decides what the
 * reset carries.
 *
 * A topic's version moves this way and no other: Destroy & recreate rebuilds it
 * on the version it is pinned to, and a restart touches nothing.
 *
 * The version it is on is read from the hub's record here rather than handed
 * over, because both the dashboard and a sidebar row open this and only one of
 * them holds the record.
 */
export function ImageVersionDialog({
  api,
  topic,
  opener,
  onCancel,
  onAccepted,
}: {
  api: HubClient
  topic: { id: string; name: string }
  opener?: RefObject<HTMLElement | null>
  onCancel: () => void
  /** The hub accepted the rebuild; it is running now. */
  onAccepted: () => void
}) {
  const [images, setImages] = useState<ImageChoice>({ state: 'loading' })
  const [snapshot, setSnapshot] = useState<TopicLifecycle>()
  const [failure, setFailure] = useState<string>()
  const [picked, setPicked] = useState<string>()
  const [asking, setAsking] = useState(false)

  useEffect(() => {
    let stale = false
    api
      .sandboxImages()
      .then((answer) => {
        if (!stale) setImages({ state: 'listed', ...answer })
      })
      .catch((error: Error) => {
        if (!stale) setImages({ state: 'refused', error: error.message })
      })

    return () => {
      stale = true
    }
  }, [api])

  // The record: the version the topic is on, and the line under the title. The
  // rebuild question reads it again for the revision it sends — that read is
  // the one the reset is about, and it happens once the operator has answered.
  useEffect(() => {
    let stale = false
    api
      .topicLifecycle(topic.id)
      .then((lifecycle) => {
        if (stale) return
        if (lifecycle === undefined) setFailure('that topic has no lifecycle record')
        else setSnapshot(lifecycle)
      })
      .catch((error: Error) => {
        if (!stale) setFailure(error.message)
      })

    return () => {
      stale = true
    }
  }, [api, topic.id])

  const current = snapshot?.imageTag ?? ''
  const chosen = picked ?? current

  if (asking) {
    return (
      <LifecycleQuestion
        api={api}
        kind="recreate"
        topic={topic}
        imageTag={{ from: current, to: chosen }}
        opener={opener}
        onBack={() => setAsking(false)}
        onCancel={onCancel}
        onAccepted={onAccepted}
      />
    )
  }

  const listed = images.state === 'listed' ? images : undefined
  const refusal = images.state === 'refused' ? images.error : undefined

  return (
    <Modal
      title="Change image version"
      subtitle={
        snapshot === undefined ? topic.name : `${topic.name} · ${snapshot.state} · image ${current}`
      }
      opener={opener}
      onCancel={onCancel}
      footer={
        <>
          {/*
            The record's own trouble, where the rebuild question on the next
            page says the same kind of thing. The field's line below is the
            registry listing's and nothing else.
          */}
          {failure === undefined ? (
            snapshot === undefined ? (
              <span className="mr-auto min-w-0 font-mono text-2xs text-dim">
                reading the record…
              </span>
            ) : null
          ) : (
            <span role="alert" className="mr-auto min-w-0 font-mono text-2xs text-bad-ink">
              {failure}
            </span>
          )}
          <button type="button" className="btn" onClick={onCancel}>
            Cancel
          </button>
          <button
            type="button"
            className="btn btn-primary"
            disabled={listed === undefined || snapshot === undefined || chosen === current}
            onClick={() => setAsking(true)}
          >
            Continue
          </button>
        </>
      }
    >
      {/* The picker is half the field: the choice is a version number, not the
          repository path the field is sized for. */}
      <Field label="Image" helper={refusal} wrong={refusal !== undefined}>
        {refusal === undefined &&
        failure === undefined &&
        (listed === undefined || snapshot === undefined) ? (
          <Skeleton className="h-8 w-1/2 min-w-[min(100%,12rem)]" />
        ) : (
          <Select
            label="Image"
            className="h-8 w-1/2 min-w-[min(100%,12rem)] rounded-lg border-line-2 bg-card px-2.5 font-mono text-sm tracking-normal normal-case text-ink hover:bg-paper"
            value={chosen}
            items={
              listed === undefined
                ? []
                : listed.versions.map((version) => ({ value: version, label: version }))
            }
            onChange={setPicked}
            disabled={listed === undefined}
          />
        )}
      </Field>
    </Modal>
  )
}
