import clsx from 'clsx'

type LineKind = 'add' | 'del' | 'hunk' | 'meta' | 'ctx'

function lineKind(line: string): LineKind {
  if (line.startsWith('+++') || line.startsWith('---')) return 'meta'
  if (line.startsWith('@@')) return 'hunk'
  if (line.startsWith('+')) return 'add'
  if (line.startsWith('-')) return 'del'
  if (line.startsWith('diff ') || line.startsWith('index ') || line.startsWith('\\')) return 'meta'
  return 'ctx'
}

const LINE_CLASS: Record<LineKind, string> = {
  add: 'bg-success-soft text-success',
  del: 'bg-danger-soft text-danger',
  hunk: 'text-accent',
  meta: 'text-muted font-semibold',
  ctx: 'text-fg',
}

/**
 * Read-only unified diff (`diff -u` text) with +/- line colouring. For
 * whole-file side-by-side comparisons use the Monaco DiffViewer instead.
 */
export default function UnifiedDiff({ diff, className }: { diff: string; className?: string }) {
  const lines = diff.replace(/\n$/, '').split('\n')
  return (
    <pre
      className={clsx('m-0 overflow-x-auto rounded-md border border-border bg-shell py-1.5 font-mono text-xs leading-snug', className)}
      data-testid="unified-diff"
    >
      {lines.map((line, i) => {
        const kind = lineKind(line)
        return (
          <div key={i} className={clsx('whitespace-pre px-3', LINE_CLASS[kind])} data-kind={kind}>
            {line || ' '}
          </div>
        )
      })}
    </pre>
  )
}
