import type { SandboxStorageCapacities } from '../api/protocol.ts'
import { number } from '../ui/format.ts'
import { Field, NumberInput } from '../ui/kit.tsx'

export const GIB = 1024 ** 3
export const MIB = 1024 ** 2
export const DISKS = [
  ['rootBytes', 'Root', 'root'],
  ['workingBytes', 'Docker working data', 'working'],
  ['volumeBytes', 'Docker volumes', 'volumes'],
] as const

/**
 * The smallest capacity a disk may be set to, in whole GiB: what is saved, or
 * what is applied on the running Sandbox when that is larger — hubd refuses
 * anything below either — rounded up, so a capacity saved in MiB by an
 * earlier version leaves a floor the whole-GiB field can express.
 */
export function capacityFloor(
  desired: SandboxStorageCapacities,
  applied: SandboxStorageCapacities | undefined,
): SandboxStorageCapacities {
  const floor = (key: keyof SandboxStorageCapacities) =>
    Math.ceil(Math.max(desired[key], applied?.[key] ?? 0) / GIB) * GIB
  return {
    rootBytes: floor('rootBytes'),
    workingBytes: floor('workingBytes'),
    volumeBytes: floor('volumeBytes'),
  }
}

/** Whether every disk is a whole number of GiB at or above its floor. */
export function capacitiesValid(
  value: SandboxStorageCapacities,
  minimum: SandboxStorageCapacities | undefined,
): boolean {
  return DISKS.every(([key]) => capacityProblem(value[key], minimum?.[key]) === '')
}

/** Why a capacity is refused, or nothing. Zero is refused as a capacity, allowed as a reserve. */
export function capacityProblem(bytes: number, floor: number | undefined, zero = false): string {
  if (!Number.isFinite(bytes) || bytes < 0 || (bytes === 0 && !zero) || bytes % GIB !== 0)
    return 'Whole GiB only'
  if (floor !== undefined && bytes < floor)
    return `Shrinking is refused below ${number(floor / GIB)} GiB`
  return ''
}

export function CapacityFields({
  value,
  minimum,
  applied,
  onChange,
  disabled,
}: {
  value: SandboxStorageCapacities
  minimum?: SandboxStorageCapacities
  applied?: SandboxStorageCapacities
  onChange: (value: SandboxStorageCapacities) => void
  disabled?: boolean
}) {
  return (
    <div className="grid gap-3">
      {DISKS.map(([key, label]) => (
        <GibField
          key={key}
          label={`${label} capacity (GiB)`}
          bytes={value[key]}
          floor={minimum?.[key]}
          applied={applied?.[key]}
          disabled={disabled}
          onChange={(bytes) => onChange({ ...value, [key]: bytes })}
        />
      ))}
    </div>
  )
}

/**
 * One whole-GiB input. Under it, one line: what is applied on the running
 * Sandbox, or, while the value is refused, why.
 */
export function GibField({
  label,
  bytes,
  floor,
  applied,
  zero = false,
  disabled,
  onChange,
}: {
  label: string
  bytes: number
  floor?: number
  applied?: number
  zero?: boolean
  disabled?: boolean
  onChange: (bytes: number) => void
}) {
  // A value that has not arrived yet is nothing to warn about.
  const problem = Number.isNaN(bytes) && disabled ? '' : capacityProblem(bytes, floor, zero)
  const helper =
    problem || (applied === undefined ? undefined : `applied ${number(applied / GIB, 0, 2)} GiB`)
  return (
    <Field control label={label} helper={helper} wrong={problem !== ''}>
      <NumberInput
        label={label}
        required
        aria-label={label}
        min={floor === undefined ? (zero ? 0 : 1) : floor / GIB}
        step={1}
        smallStep={1}
        disabled={disabled}
        value={Number.isFinite(bytes) ? bytes / GIB : null}
        onValueChange={(value) => onChange(value === null ? Number.NaN : value * GIB)}
        className="w-44"
      />
    </Field>
  )
}
