import type { JSX } from 'react'

export interface PillOption<T extends string> {
  value: T
  label: string
}

const pillClass =
  'inline-flex min-h-[44px] items-center justify-center rounded-full border px-3.5 text-[13px] font-medium transition-colors duration-150 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-cobalt sm:min-h-[34px]'

/** One setting shown as a row of choices. */
export function PillGroup<T extends string>({
  label,
  description,
  value,
  options,
  disabled = false,
  onChange,
}: {
  label: string
  description?: string
  value: T
  options: ReadonlyArray<PillOption<T>>
  disabled?: boolean
  onChange: (value: T) => void
}): JSX.Element {
  return (
    <div className="px-4 py-3 sm:px-5">
      <p className="text-sm font-medium text-ink">{label}</p>
      {description ? <p className="mt-0.5 max-w-[60ch] text-[13px] leading-[1.45] text-muted">{description}</p> : null}
      <div role="group" aria-label={label} className="mt-2 flex flex-wrap gap-1.5">
        {options.map((option) => (
          <button
            key={option.value} type="button" disabled={disabled} aria-pressed={option.value === value} onClick={() => onChange(option.value)}
            className={`${pillClass} disabled:cursor-not-allowed disabled:opacity-60 ${option.value === value ? 'border-cobalt/40 bg-cobalt-soft text-cobalt' : 'border-border bg-canvas text-muted hover:bg-surface-hover hover:text-ink'}`}
          >
            {option.label}
          </button>
        ))}
      </div>
    </div>
  )
}
