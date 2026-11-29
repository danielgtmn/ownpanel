import { Button } from '@ui-sdk/react/button'
import { Menu, MenuContent, MenuItem, MenuSeparator, MenuTrigger } from '@ui-sdk/react/menu'
import { useRef, type ReactNode } from 'react'
import { splitActions, type MoreAction } from './moreActions.ts'

type Props = {
  // Names the row for screen readers, like the mailbox's address.
  subject: string
  // The few actions people use often, as buttons.
  children?: ReactNode
  more: MoreAction[]
}

function Item({ action, onChosen }: { action: MoreAction; onChosen: (action: MoreAction) => void }) {
  return (
    <MenuItem
      destructive={action.destructive}
      render={action.href ? <a href={action.href} download={action.download ? '' : undefined} /> : undefined}
      // Not awaited: an action that asks first opens its own dialog, so the menu closes right away.
      onSelect={() => {
        onChosen(action)
        void action.onSelect?.()
      }}
    >
      {action.label}
    </MenuItem>
  )
}

// The actions of a list row: the common ones as buttons, the rest in a "More" menu.
export function RowActions({ subject, children, more }: Props) {
  const { safe, destructive } = splitActions(more)
  const chosen = useRef<MoreAction | null>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const choose = (action: MoreAction) => {
    chosen.current = action
  }
  // An action that opens a panel moves focus into it; everything else returns to the More button.
  const finalFocus = () => {
    const opens = chosen.current?.opens
    chosen.current = null
    return (opens ? document.getElementById(opens) : null) ?? trigger.current
  }
  return (
    <div className="record-actions">
      {children}
      {more.length > 0 ? (
        <Menu>
          <MenuTrigger render={<Button ref={trigger} />}>
            More<span className="visually-hidden"> for {subject}</span>
          </MenuTrigger>
          <MenuContent align="end" finalFocus={finalFocus}>
            {safe.map((action) => (
              <Item key={action.id} action={action} onChosen={choose} />
            ))}
            {safe.length > 0 && destructive.length > 0 ? <MenuSeparator /> : null}
            {destructive.map((action) => (
              <Item key={action.id} action={action} onChosen={choose} />
            ))}
          </MenuContent>
        </Menu>
      ) : null}
    </div>
  )
}
