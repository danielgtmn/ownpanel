import { Button } from '@ui-sdk/react/button'

type ErrorStateProps = {
  title?: string
  message: string
  // Return a promise (for example a query's `refetch()`) to keep the button busy until it settles.
  onRetry?: () => void | Promise<unknown>
  retryLabel?: string
}

export function ErrorState({
  title = "Couldn't load this page",
  message,
  onRetry,
  retryLabel = 'Try again',
}: ErrorStateProps) {
  return (
    <div className="empty-state" data-tone="danger">
      <h2>{title}</h2>
      <p className="muted">{message}</p>
      {onRetry ? (
        <Button onClick={() => onRetry()} pendingAnnouncement="Loading">
          {retryLabel}
        </Button>
      ) : null}
    </div>
  )
}
