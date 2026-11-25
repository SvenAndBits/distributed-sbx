export function ProjectConfiguration({
  onEdit,
  disabled,
}: {
  onEdit: () => void
  disabled: boolean
}) {
  return (
    <section aria-label="Configuration" className="grid gap-2 p-4">
      <div className="flex items-baseline gap-3">
        <h3 className="text-sm font-medium">Configuration</h3>
        <span className="flex-1" />
        <button type="button" className="btn" disabled={disabled} onClick={onEdit}>
          Edit
        </button>
      </div>
    </section>
  )
}
