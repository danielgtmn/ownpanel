// One rare action of a row. An action with href is a link (download: the file is saved).
export type MoreAction = {
  id: string
  label: string
  onSelect?: () => unknown
  href?: string
  download?: boolean
  destructive?: boolean
}

// Destructive actions go last, after a separator.
export function splitActions(more: MoreAction[]): { safe: MoreAction[]; destructive: MoreAction[] } {
  return { safe: more.filter((action) => !action.destructive), destructive: more.filter((action) => action.destructive) }
}
