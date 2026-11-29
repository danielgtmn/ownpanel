// The keys of the data the account page loads. The account's requests don't refresh the page's data by
// themselves (they go to the mail server, not through the panel's client); its changes are mutations,
// which refresh what is shown once they settle. Tests fill them in with `setQueryData`.
export const collectionsKey = ["account", "collections"] as const;

// Calendars and address books others shared with the person.
export const receivedCollectionsKey = [
  "account",
  "received-collections",
] as const;

// The people of the organisation a calendar or address book may be shared with (suggestions).
export const sharePeopleKey = ["account", "share-people"] as const;

// The filters of the own mailbox (mailbox undefined) or of one the person manages.
export const filtersKey = (mailbox?: string) =>
  ["account", "filters", mailbox ?? ""] as const;

// The AI programs connected to the mailbox.
export const connectedProgramsKey = ["account", "connected-programs"] as const;

// A program asking to be connected (the request id from the page's address).
export const connectRequestKey = (id: string) =>
  ["account", "connect", id] as const;
export const isConnectRequestKey = (key: readonly unknown[]) =>
  key[0] === "account" && key[1] === "connect";
