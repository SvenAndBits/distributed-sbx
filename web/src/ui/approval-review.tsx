import { type ReactNode, useState } from 'react'
import { Modal, OptionList } from './kit.tsx'

/** Fleet and MCP use the same review, denial, scope selection and read-only expiry state. */
export function ApprovalReview<D extends string>({
  title,
  subtitle,
  choices,
  busy,
  disabled,
  gone,
  failure,
  onClose,
  decide,
  children,
}: {
  title: string
  subtitle: string
  choices: [
    { value: D; label: string; action: string },
    ...{ value: D; label: string; action: string }[],
  ]
  busy: boolean
  disabled: boolean
  gone: boolean
  failure?: string
  onClose: () => void
  decide: (decision: D | 'deny') => void
  children: ReactNode
}) {
  const [decision, setDecision] = useState(choices[0].value)
  return (
    <Modal
      title={title}
      subtitle={subtitle}
      sealed={busy}
      onCancel={onClose}
      footer={
        <>
          <button
            type="button"
            className="btn btn-danger mr-auto"
            disabled={busy || disabled}
            onClick={() => decide('deny')}
          >
            Deny
          </button>
          <button type="button" className="btn" disabled={busy} onClick={onClose}>
            {gone ? 'Close' : 'Later'}
          </button>
          <button
            type="button"
            className="btn btn-primary"
            disabled={busy || disabled}
            onClick={() => decide(decision)}
          >
            {busy ? 'Saving…' : choices.find((choice) => choice.value === decision)?.action}
          </button>
        </>
      }
    >
      {children}
      <OptionList
        name="Approval scope"
        chosen={decision}
        onChoose={(value) => setDecision(value as D)}
        choices={choices.map((choice) => ({ ...choice, disabled: busy || disabled }))}
      />
      {failure && (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      )}
    </Modal>
  )
}
