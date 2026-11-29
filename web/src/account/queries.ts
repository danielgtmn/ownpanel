// The keys of the data the account page loads. The account's requests don't refresh the page's data by
// themselves (they go to the mail server, not through the panel's client); its changes are mutations,
// which refresh what is shown once they settle. Tests fill them in with `setQueryData`.
export const collectionsKey = ['account', 'collections'] as const

// The filters of the own mailbox (mailbox undefined) or of one the person manages.
export const filtersKey = (mailbox?: string) => ['account', 'filters', mailbox ?? ''] as const
