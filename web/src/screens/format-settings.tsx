import { type ReactNode, useState } from 'react'

import { humanSize } from '../ui/files.ts'
import {
  chooseFormats,
  DATE_FORMATS,
  type DateFormat,
  type Formats,
  NUMBER_FORMATS,
  type NumberFormat,
  number,
  stamp,
  systemExamples,
  TIME_FORMATS,
  type TimeFormat,
  useFormats,
  when,
} from '../ui/format.ts'
import { Notice } from '../ui/notice.tsx'
import { Select } from '../ui/select.tsx'
import { Card, Row } from '../ui/settings-row.tsx'
import { SettingsHeading } from './settings-sections.tsx'

const DATE_LABELS: Record<Exclude<DateFormat, 'system'>, string> = {
  'dmy-dot': 'DD.MM.YYYY',
  'dmy-slash': 'DD/MM/YYYY',
  mdy: 'MM/DD/YYYY',
  iso: 'YYYY-MM-DD',
}
const TIME_LABELS: Record<Exclude<TimeFormat, 'system'>, string> = {
  h24: '24-hour (14:05)',
  h12: '12-hour (2:05 PM)',
}
const NUMBER_LABELS: Record<Exclude<NumberFormat, 'system'>, string> = {
  'comma-dot': '1,234.5',
  'dot-comma': '1.234,5',
  'space-comma': '1\u202f234,5',
  'apostrophe-dot': '1’234.5',
}

/** The sample values the preview formats: a file size and a count. */
const SAMPLE_BYTES = 5_400_000
const SAMPLE_NUMBER = 1_234_567.89

/**
 * Settings › Formats: the date order, clock and number separators every screen
 * uses, and a preview of the formats with sample values. Saved on change.
 */
export function FormatSettings() {
  const chosen = useFormats()
  const [failure, setFailure] = useState('')
  const now = new Date()
  const system = systemExamples(now)
  const lastYear = new Date(now.getFullYear() - 1, now.getMonth(), now.getDate(), 9, 40)
  const choose = (change: Partial<Formats>) =>
    setFailure(chooseFormats({ ...chosen, ...change }) ?? '')
  const dates = DATE_FORMATS.map((value) => ({
    value,
    label: value === 'system' ? `System (${system.date})` : DATE_LABELS[value],
  }))
  const times = TIME_FORMATS.map((value) => ({
    value,
    label: value === 'system' ? `System (${system.time})` : TIME_LABELS[value],
  }))
  const numbers = NUMBER_FORMATS.map((value) => ({
    value,
    label: value === 'system' ? `System (${system.number})` : NUMBER_LABELS[value],
  }))

  return (
    <section id="format-settings" className="grid scroll-mt-24 gap-3 border-t border-line pt-6">
      <SettingsHeading id="format-settings" />
      <Card>
        <Row
          line="Date"
          actions={
            <Select
              label="Date format"
              items={dates}
              value={chosen.date}
              onChange={(date) => choose({ date })}
              className="w-52"
            />
          }
        />
        <Row
          line="Time"
          actions={
            <Select
              label="Time format"
              items={times}
              value={chosen.time}
              onChange={(time) => choose({ time })}
              className="w-52"
            />
          }
        />
        <Row
          line="Numbers"
          actions={
            <Select
              label="Number format"
              items={numbers}
              value={chosen.number}
              onChange={(next) => choose({ number: next })}
              className="w-52"
            />
          }
        />
      </Card>
      {failure ? <Notice severity="error">{failure}</Notice> : null}
      <h4 className="font-mono text-2xs text-faint">Preview</h4>
      <Card>
        <Row line="Date and time" actions={<Value>{when(now.toISOString())}</Value>} />
        <Row
          line="Table column"
          actions={
            <Value>
              <span className="grid tabular-nums">
                <span>{stamp(now.toISOString())}</span>
                <span>{stamp(lastYear.toISOString())}</span>
              </span>
            </Value>
          }
        />
        <Row line="Number" actions={<Value>{number(SAMPLE_NUMBER, 0, 2)}</Value>} />
        <Row line="Size" actions={<Value>{humanSize(SAMPLE_BYTES)}</Value>} />
      </Card>
    </section>
  )
}

function Value({ children }: { children: ReactNode }) {
  return <span className="font-mono text-xs text-ink-2">{children}</span>
}
